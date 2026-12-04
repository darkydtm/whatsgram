package coordinator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
	"github.com/darkydtm/whatsgram/internal/media"
	"github.com/darkydtm/whatsgram/internal/store"
)

func (c *Coordinator) RunDeliveryLoop(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		err := c.StepDelivery(ctx)
		if err != nil {
			if errors.Is(err, store.ErrNoWork) {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(c.options.PollInterval):
					continue
				}
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(c.options.PollInterval):
				continue
			}
		}
	}
}

func (c *Coordinator) StepDelivery(ctx context.Context) error {
	now := time.Now()
	delivery, err := c.store.ClaimDelivery(ctx, now, c.options.LeaseDuration)
	if err != nil {
		return err
	}

	if delivery.Platform == domain.WhatsApp && !c.waPort.IsConnected() {
		notConnErr := domain.AdapterError{
			Class: domain.Transient,
			Code:  "not_connected",
		}
		if failErr := c.handleDeliveryError(ctx, delivery, notConnErr, false, now); failErr != nil {
			return failErr
		}
		return notConnErr
	}

	unresolvedReply := false
	if delivery.Text != nil && delivery.Text.ReplyTo != nil {
		content, pending, resolveErr := c.resolveReplyTo(ctx, delivery.Platform, delivery.EchoActor, *delivery.Text)
		if resolveErr != nil {
			retryErr := domain.AdapterError{Class: domain.Transient, Cause: resolveErr}
			if failErr := c.handleDeliveryError(ctx, delivery, retryErr, false, now); failErr != nil {
				return failErr
			}
			return resolveErr
		}
		if pending && !delivery.ReplyDeadline.IsZero() && now.Before(delivery.ReplyDeadline) {
			availableAt := now.Add(time.Second)
			if availableAt.After(delivery.ReplyDeadline) {
				availableAt = delivery.ReplyDeadline
			}
			return c.store.FailDelivery(ctx, delivery.ID, delivery.LeaseToken, domain.RecoveryDecision{
				State: "pending", ErrorClass: domain.Transient, AvailableAt: availableAt,
			}, now)
		}
		unresolvedReply = content.ReplyTo == nil
		delivery.Text = &content
	}

	beginErr := c.store.BeginSend(ctx, delivery.ID, delivery.LeaseToken, now)
	if beginErr != nil {
		if failErr := c.handleDeliveryError(ctx, delivery, beginErr, false, now); failErr != nil {
			return failErr
		}
		return beginErr
	}

	var sendResult domain.SendResult
	var sendErr error

	switch delivery.Platform {
	case domain.Telegram:
		sendResult, sendErr = c.sendTelegram(ctx, delivery)
	case domain.WhatsApp:
		sendResult, sendErr = c.sendWhatsApp(ctx, delivery, unresolvedReply)
	default:
		sendErr = domain.AdapterError{
			Class: domain.Permanent,
			Code:  "invalid_target",
		}
	}

	if sendErr != nil {
		if failErr := c.handleDeliveryError(ctx, delivery, sendErr, true, now); failErr != nil {
			return failErr
		}
		return sendErr
	}

	completion := domain.Completion{
		Result:         sendResult,
		AppliedVersion: delivery.ExpectedVersion,
	}

	if delivery.Platform == domain.WhatsApp && delivery.WhatsAppSendID != "" {
		completion.EchoKeys = []string{delivery.WhatsAppSendID}
	}

	if len(completion.Result.Parts) == 0 && delivery.Kind == "message.create" {

		return c.handleDeliveryError(ctx, delivery, domain.AdapterError{Class: domain.Uncertain, Code: "no_parts", MayHaveApplied: true}, true, now)
	}

	if err := c.store.CompleteDelivery(ctx, delivery.ID, delivery.LeaseToken, completion, now); err != nil {
		return err
	}

	c.pendingCount.Add(-1)
	return nil
}

func (c *Coordinator) sendTelegramMedia(ctx context.Context, delivery domain.Delivery, topic domain.TopicRef, content *domain.TextContent) (domain.SendResult, error, bool) {
	if delivery.Platform != domain.Telegram {
		return domain.SendResult{}, nil, false
	}
	mediaRef := delivery.Media
	if mediaRef == nil {

		if !strings.Contains(delivery.OperationKey, ":photo") {
			return domain.SendResult{}, nil, false
		}
		mediaRef = &domain.MediaRef{Kind: domain.MediaPhoto, MimeType: "image/jpeg"}
	}
	if len(delivery.RawPayload) == 0 {

		if strings.TrimSpace(content.Text) == "" {
			content.Text = fmt.Sprintf("[Media unavailable: %s]", mediaRef.Kind)
		}
		return domain.SendResult{}, nil, false
	}
	downloaded, err := c.waPort.DownloadMedia(ctx, delivery.RawPayload)
	data := downloaded.Data
	if err != nil || len(data) == 0 {
		if strings.TrimSpace(content.Text) == "" {
			content.Text = fmt.Sprintf("[Media unavailable: %s]", mediaRef.Kind)
		}
		return domain.SendResult{}, nil, false
	}

	if mediaRef.MimeType == "" && downloaded.MimeType != "" {
		mediaRef = &domain.MediaRef{Kind: mediaRef.Kind, MimeType: downloaded.MimeType, FileName: downloaded.FileName, Bytes: mediaRef.Bytes}
	}

	var cleanup func() error
	if mediaRef.Kind == domain.MediaVoice && c.options.Transcoder != nil {
		if converted, convErr := c.options.Transcoder.ProcessVoiceWAToTG(ctx, bytes.NewReader(data), int64(len(data))); convErr == nil {
			if body, readErr := os.ReadFile(converted.Path); readErr == nil && len(body) > 0 {
				data = body
				mediaRef = &domain.MediaRef{Kind: domain.MediaVoice, MimeType: "audio/ogg", FileName: converted.Filename, Bytes: int64(len(body))}
			}
			cleanup = converted.Cleanup
		} else {

			var conv *media.ConversionError
			if errors.As(convErr, &conv) {
				c.warn("voice conversion failed, sending the source container", "reason", conv.Reason, "transient", conv.Transient, "error", convErr)
			} else {
				c.warn("voice conversion failed, sending the source container", "error", convErr)
			}
		}
	}
	if cleanup != nil {
		defer func() { _ = cleanup() }()
	}
	caption := content.Text
	captionEntities := content.Entities
	var overflow string
	if media.UTF16Length(caption) > media.TelegramCaptionLimit {
		primary, rest := media.SplitCaption(caption, media.TelegramCaptionLimit)

		captionEntities = trimEntities(captionEntities, 0, media.UTF16Length(primary))
		caption, overflow = primary, rest
	}
	var res domain.SendResult
	if mediaRef.Kind == domain.MediaPhoto {
		res, err = c.tgPort.SendPhoto(ctx, domain.SendPhotoRequest{
			OperationKey:  delivery.OperationKey,
			TelegramTopic: topic,
			Caption:       caption,
			ReplyTo:       content.ReplyTo,
			Entities:      captionEntities,
			FileName:      mediaRef.FileName,
			Data:          data,
		})
	} else {
		out := *mediaRef
		out.Caption = caption
		if mediaRef.Kind == domain.MediaSticker {

			if overflow != "" {
				caption += overflow
				overflow = ""
			}
			if caption != "" {
				overflow = caption
			}
			out.Caption = ""
		}
		res, err = c.tgPort.SendMedia(ctx, domain.SendMediaRequest{
			OperationKey:  delivery.OperationKey,
			TelegramTopic: topic,
			Media:         out,
			ReplyTo:       content.ReplyTo,
			Entities:      captionEntities,
			Data:          data,
		})
	}
	if err != nil {
		return res, err, true
	}
	if overflow != "" {

		extra, err := c.sendTelegramTextParts(ctx, delivery, topic, overflow, domain.RoleCaptionOverflow)
		if err != nil {
			return res, err, true
		}
		res.Parts = append(res.Parts, extra...)
	}
	return res, nil, true
}

func trimEntities(entities []domain.TextEntity, start, length int) []domain.TextEntity {
	if len(entities) == 0 || length <= 0 {
		return nil
	}
	end := start + length
	out := make([]domain.TextEntity, 0, len(entities))
	for _, e := range entities {
		if e.StartUTF16 < start || e.StartUTF16 >= end {
			continue
		}
		stop := e.StartUTF16 + e.LengthUTF16
		if stop > end {
			stop = end
		}
		if stop <= e.StartUTF16 {
			continue
		}
		e.StartUTF16 -= start
		e.LengthUTF16 = stop - (e.StartUTF16 + start)
		out = append(out, e)
	}
	return out
}

func (c *Coordinator) sendTelegramTextParts(ctx context.Context, delivery domain.Delivery, topic domain.TopicRef, text string, role string) ([]domain.DeliveredPart, error) {
	chunks := media.SplitText(text, media.TelegramTextLimit)
	parts := make([]domain.DeliveredPart, 0, len(chunks))
	for i, chunk := range chunks {
		if chunk == "" {
			continue
		}
		res, err := c.tgPort.SendText(ctx, domain.SendTextRequest{
			OperationKey:  fmt.Sprintf("%s:overflow:%d", delivery.OperationKey, i),
			TelegramTopic: topic,
			Content:       domain.TextContent{Text: chunk},
		})
		if err != nil {
			return parts, err
		}
		for _, p := range res.Parts {
			p.Index = len(parts)
			p.Role = role
			parts = append(parts, p)
		}
	}
	return parts, nil
}

func (c *Coordinator) sendTelegram(ctx context.Context, delivery domain.Delivery) (domain.SendResult, error) {
	topic := domain.TopicRef{
		ChatID:     c.cfg.Telegram.ChatID,
		Generation: delivery.TopicGeneration,
	}

	if delivery.EchoActor != "" {
		chat, err := c.store.Chat(ctx, delivery.EchoActor)
		if err == nil && chat.Topic != nil {
			topic = *chat.Topic
		}
	}

	switch delivery.Kind {
	case "message.create":
		content := domain.TextContent{}
		if delivery.Text != nil {
			content = *delivery.Text
		}

		if mediaResult, err, handled := c.sendTelegramMedia(ctx, delivery, topic, &content); handled {
			return mediaResult, err
		}

		isCaption := strings.Contains(delivery.OperationKey, "caption")
		limit := media.TelegramTextLimit
		if isCaption {
			limit = media.TelegramCaptionLimit
		}

		if media.UTF16Length(content.Text) > limit {
			var chunks []string
			var roles []string

			if isCaption {
				p, o := media.SplitCaption(content.Text, media.TelegramCaptionLimit)
				chunks = append(chunks, p)
				roles = append(roles, domain.RolePrimary)
				if o != "" {
					overflows := media.SplitText(o, media.TelegramTextLimit)
					for _, ov := range overflows {
						if ov != "" {
							chunks = append(chunks, ov)
							roles = append(roles, domain.RoleCaptionOverflow)
						}
					}
				}
			} else {
				chunks = media.SplitText(content.Text, media.TelegramTextLimit)
				for i := range chunks {
					if i == 0 {
						roles = append(roles, domain.RolePrimary)
					} else {
						roles = append(roles, domain.RoleText)
					}
				}
			}

			var allParts []domain.DeliveredPart
			for i, chunk := range chunks {
				req := domain.SendTextRequest{
					OperationKey:  fmt.Sprintf("%s:part:%d", delivery.OperationKey, i),
					TelegramTopic: topic,
					Content: domain.TextContent{
						Text: chunk,
					},
				}
				if i == 0 {
					req.Content.ReplyTo = content.ReplyTo
					req.Content.Entities = trimEntities(content.Entities, 0, media.UTF16Length(chunk))
					req.Content.ForwardLabel = content.ForwardLabel
					req.Content.MentionTargets = content.MentionTargets
				}
				res, err := c.tgPort.SendText(ctx, req)
				if err != nil {
					return domain.SendResult{}, err
				}
				for _, p := range res.Parts {
					p.Index = i
					p.Role = roles[i]
					allParts = append(allParts, p)
				}
			}
			return domain.SendResult{
				Parts:      allParts,
				AcceptedAt: time.Now().UTC(),
			}, nil
		}

		req := domain.SendTextRequest{
			OperationKey:  delivery.OperationKey,
			TelegramTopic: topic,
			Content:       content,
		}

		res, err := c.tgPort.SendText(ctx, req)
		if err != nil {
			return domain.SendResult{}, err
		}
		if strings.Contains(delivery.OperationKey, "fallback") && len(res.Parts) > 0 {
			res.Parts[0].Role = domain.RoleFallback
		}
		return res, nil

	case "message.edit":
		if delivery.Target == nil {
			return domain.SendResult{}, domain.AdapterError{Class: domain.Permanent, Code: "invalid_target"}
		}
		content := domain.TextContent{}
		if delivery.Text != nil {
			content = *delivery.Text
		}

		targetRef := *delivery.Target
		isCaption := strings.Contains(delivery.OperationKey, "caption")
		parts, err := c.store.FindParts(ctx, *delivery.Target)
		if err == nil {
			for _, p := range parts {
				if p.Ref.Platform == domain.Telegram && !p.Deleted {
					if isCaption && (p.Role == domain.RoleCaptionOverflow || p.Capabilities&domain.CanEditCaption != 0) {
						targetRef = p.Ref
						break
					} else if !isCaption && (p.Role == domain.RolePrimary || p.Index == 0) {
						targetRef = p.Ref
						break
					}
				}
			}
		}

		part, err := c.store.Part(ctx, targetRef)
		canEdit := err == nil && part.BridgeOwned && (part.Capabilities&(domain.CanEditText|domain.CanEditCaption) != 0)
		if canEdit {
			editErr := c.tgPort.EditText(ctx, targetRef, content)
			if editErr == nil {
				return domain.SendResult{AcceptedAt: time.Now().UTC()}, nil
			}
			if errors.Is(editErr, context.Canceled) || errors.Is(editErr, context.DeadlineExceeded) {
				return domain.SendResult{}, editErr
			}
			var adapterErr domain.AdapterError
			if errors.As(editErr, &adapterErr) && (retryable(adapterErr)) {
				return domain.SendResult{}, editErr
			}
		}

		noticeText := fmt.Sprintf("✏️ Message edited: %s", content.Text)
		req := domain.SendTextRequest{
			OperationKey:  delivery.OperationKey,
			TelegramTopic: topic,
			Content: domain.TextContent{
				Text:    noticeText,
				ReplyTo: &targetRef,
			},
		}
		res, sendErr := c.tgPort.SendText(ctx, req)
		if sendErr != nil {
			return domain.SendResult{}, sendErr
		}
		if len(res.Parts) > 0 {
			existingParts, _ := c.store.FindParts(ctx, targetRef)
			res.Parts[0].Index = len(existingParts)
			res.Parts[0].Role = domain.RoleRevisionNotice
		}
		return res, nil

	case "message.revoke":
		if delivery.Target == nil {
			return domain.SendResult{}, domain.AdapterError{Class: domain.Permanent, Code: "invalid_target"}
		}
		parts, err := c.store.FindParts(ctx, *delivery.Target)
		var tgParts []domain.DeliveredPart
		if err == nil {
			for _, p := range parts {
				if p.Ref.Platform == domain.Telegram {
					tgParts = append(tgParts, p)
				}
			}
		}
		if len(tgParts) == 0 {
			tgParts = []domain.DeliveredPart{{Ref: *delivery.Target}}
		}

		var deletedParts []domain.DeliveredPart
		var lastErr error
		for _, p := range tgParts {
			delErr := c.tgPort.Delete(ctx, p.Ref)
			if delErr != nil {
				lastErr = delErr
			} else {
				p.Deleted = true
				deletedParts = append(deletedParts, p)
			}
		}

		if len(deletedParts) > 0 && lastErr == nil {
			return domain.SendResult{AcceptedAt: time.Now().UTC()}, nil
		}
		if lastErr != nil {
			if errors.Is(lastErr, context.Canceled) || errors.Is(lastErr, context.DeadlineExceeded) {
				return domain.SendResult{}, lastErr
			}
			var adapterErr domain.AdapterError
			if errors.As(lastErr, &adapterErr) && (retryable(adapterErr)) {
				return domain.SendResult{}, lastErr
			}
		}

		req := domain.SendTextRequest{
			OperationKey:  delivery.OperationKey,
			TelegramTopic: topic,
			Content: domain.TextContent{
				Text:    "🗑 Message revoked by sender",
				ReplyTo: delivery.Target,
			},
		}
		res, sendErr := c.tgPort.SendText(ctx, req)
		if sendErr != nil {
			if lastErr != nil {
				return domain.SendResult{}, lastErr
			}
			return domain.SendResult{}, sendErr
		}
		if len(res.Parts) > 0 {
			existingParts, _ := c.store.FindParts(ctx, *delivery.Target)
			res.Parts[0].Index = len(existingParts)
			res.Parts[0].Role = domain.RoleFallback
		}
		return res, nil

	case "reaction.set":
		if delivery.Target == nil {
			return domain.SendResult{}, domain.AdapterError{Class: domain.Permanent, Code: "invalid_target"}
		}
		emoji := ""
		if delivery.Text != nil {
			emoji = delivery.Text.Text
		}
		if err := c.tgPort.SetOwnReaction(ctx, *delivery.Target, emoji); err != nil {
			return domain.SendResult{}, err
		}
		return domain.SendResult{AcceptedAt: time.Now().UTC()}, nil

	default:
		return domain.SendResult{}, domain.AdapterError{Class: domain.Permanent, Code: "invalid_target"}
	}
}

func (c *Coordinator) transcodeForWhatsApp(ctx context.Context, ref domain.MediaRef, data []byte) ([]byte, domain.MediaRef, bool) {
	if c.options.Transcoder == nil {
		return data, ref, false
	}
	var (
		converted *media.MediaFile
		err       error
	)
	switch ref.Kind {
	case domain.MediaVoice, domain.MediaAudio:
		converted, err = c.options.Transcoder.ProcessVoiceTGToWA(ctx, bytes.NewReader(data), int64(len(data)))
	case domain.MediaVideo:
		converted, err = c.options.Transcoder.ProcessVideo(ctx, bytes.NewReader(data), int64(len(data)), false)
	case domain.MediaAnimation:

		converted, err = c.options.Transcoder.ProcessVideo(ctx, bytes.NewReader(data), int64(len(data)), true)
	default:
		return data, ref, false
	}
	if err != nil || converted == nil {

		var conv *media.ConversionError
		if errors.As(err, &conv) {
			c.warn("media conversion failed, sending the source bytes", "kind", ref.Kind, "reason", conv.Reason, "transient", conv.Transient, "error", err)
		} else if err != nil {
			c.warn("media conversion failed, sending the source bytes", "kind", ref.Kind, "error", err)
		}
		return data, ref, false
	}
	defer func() { _ = converted.Cleanup() }()
	body, readErr := os.ReadFile(converted.Path)
	if readErr != nil || len(body) == 0 {
		return data, ref, false
	}
	out := ref
	if converted.MimeType != "" {
		out.MimeType = converted.MimeType
	}
	if converted.Kind == media.KindVoice {
		out.Kind = domain.MediaVoice
	}
	out.Bytes = int64(len(body))
	return body, out, true
}

func (c *Coordinator) sendWhatsApp(ctx context.Context, delivery domain.Delivery, unresolvedReply bool) (domain.SendResult, error) {
	switch delivery.Kind {
	case "message.create":
		content := domain.TextContent{}
		if delivery.Text != nil {
			content = *delivery.Text
		}

		isPhoto := delivery.Media != nil && delivery.Media.Kind == domain.MediaPhoto
		if media := delivery.Media; media != nil && media.Kind != domain.MediaPhoto && len(delivery.RawPayload) > 0 {

			var meta struct {
				FileID string `json:"file_id"`
			}
			if json.Unmarshal(delivery.RawPayload, &meta) == nil && meta.FileID != "" {
				fileBytes, err := c.tgPort.DownloadFile(ctx, meta.FileID)
				if err == nil && len(fileBytes) > 0 {
					fileBytes, mediaOut, ok := c.transcodeForWhatsApp(ctx, *media, fileBytes)
					if !ok {

						mediaOut = *media
					}
					sendID := delivery.WhatsAppSendID
					if sendID == "" {
						sendID = c.waPort.AllocateSendID()
					}
					c.recordBridgeSend(sendID)
					if unresolvedReply && (mediaOut.Kind == domain.MediaAudio || mediaOut.Kind == domain.MediaVoice || mediaOut.Kind == domain.MediaSticker) {
						mediaOut.Kind = domain.MediaDocument
					}
					mediaOut.Caption = content.Text
					return c.waPort.SendMedia(ctx, domain.SendMediaRequest{
						OperationKey:   delivery.OperationKey,
						WhatsAppChat:   delivery.EchoActor,
						WhatsAppSendID: sendID,
						ReplyTo:        content.ReplyTo,
						Media:          mediaOut,
						Data:           fileBytes,
					})
				}
			}
		}
		if isPhoto && len(delivery.RawPayload) > 0 {
			var meta struct {
				FileID string `json:"file_id"`
			}
			if json.Unmarshal(delivery.RawPayload, &meta) == nil && meta.FileID != "" {
				fileBytes, err := c.tgPort.DownloadFile(ctx, meta.FileID)
				if err == nil && len(fileBytes) > 0 {
					sendID := delivery.WhatsAppSendID
					if sendID == "" {
						sendID = c.waPort.AllocateSendID()
					}
					c.recordBridgeSend(sendID)
					req := domain.SendPhotoRequest{
						OperationKey:   delivery.OperationKey,
						WhatsAppChat:   delivery.EchoActor,
						WhatsAppSendID: sendID,
						Caption:        content.Text,
						ReplyTo:        content.ReplyTo,
						Data:           fileBytes,
					}
					return c.waPort.SendPhoto(ctx, req)
				}
			}
		}

		if media.UTF16Length(content.Text) > media.WhatsAppTextCap {
			chunks := media.SplitText(content.Text, media.WhatsAppTextCap)
			var allParts []domain.DeliveredPart
			for i, chunk := range chunks {
				sendID := c.waPort.AllocateSendID()
				c.recordBridgeSend(sendID)
				req := domain.SendTextRequest{
					OperationKey:   fmt.Sprintf("%s:part:%d", delivery.OperationKey, i),
					WhatsAppSendID: sendID,
					WhatsAppChat:   delivery.EchoActor,
					Content: domain.TextContent{
						Text: chunk,
					},
				}
				if i == 0 {
					req.Content.ReplyTo = content.ReplyTo
				}
				res, err := c.waPort.SendText(ctx, req)
				if err != nil {
					return domain.SendResult{}, err
				}
				for _, p := range res.Parts {
					p.Index = i
					if i == 0 {
						p.Role = domain.RolePrimary
					} else {
						p.Role = domain.RoleText
					}
					allParts = append(allParts, p)
				}
			}
			return domain.SendResult{
				Parts:      allParts,
				AcceptedAt: time.Now().UTC(),
			}, nil
		}

		req := domain.SendTextRequest{
			OperationKey:   delivery.OperationKey,
			WhatsAppSendID: delivery.WhatsAppSendID,
			WhatsAppChat:   delivery.EchoActor,
			Content:        content,
		}

		return c.waPort.SendText(ctx, req)

	case "message.edit":
		if delivery.Target == nil {
			return domain.SendResult{}, domain.AdapterError{Class: domain.Permanent, Code: "invalid_target"}
		}
		content := domain.TextContent{}
		if delivery.Text != nil {
			content = *delivery.Text
		}

		targetRef := *delivery.Target
		isCaption := strings.Contains(delivery.OperationKey, "caption")
		parts, err := c.store.FindParts(ctx, *delivery.Target)
		if err == nil {
			for _, p := range parts {
				if p.Ref.Platform == domain.WhatsApp && !p.Deleted {
					if isCaption && (p.Role == domain.RoleCaptionOverflow || p.Capabilities&domain.CanEditCaption != 0) {
						targetRef = p.Ref
						break
					} else if !isCaption && (p.Role == domain.RolePrimary || p.Index == 0) {
						targetRef = p.Ref
						break
					}
				}
			}
		}

		err = c.waPort.EditOwnText(ctx, targetRef, content, delivery.WhatsAppSendID)
		if err != nil {
			return domain.SendResult{}, err
		}
		return domain.SendResult{AcceptedAt: time.Now().UTC()}, nil

	case "message.revoke":
		if delivery.Target == nil {
			return domain.SendResult{}, domain.AdapterError{Class: domain.Permanent, Code: "invalid_target"}
		}
		parts, err := c.store.FindParts(ctx, *delivery.Target)
		var waParts []domain.DeliveredPart
		if err == nil {
			for _, p := range parts {
				if p.Ref.Platform == domain.WhatsApp {
					waParts = append(waParts, p)
				}
			}
		}
		if len(waParts) == 0 {
			waParts = []domain.DeliveredPart{{Ref: *delivery.Target}}
		}

		var deletedParts []domain.DeliveredPart
		for _, p := range waParts {
			sendID := delivery.WhatsAppSendID
			if len(waParts) > 1 {
				sendID = c.waPort.AllocateSendID()
				c.recordBridgeSend(sendID)
			}
			err := c.waPort.Revoke(ctx, p.Ref, sendID)
			if err != nil {
				return domain.SendResult{}, err
			}
			p.Deleted = true
			deletedParts = append(deletedParts, p)
		}
		return domain.SendResult{AcceptedAt: time.Now().UTC()}, nil

	case "reaction.set":
		if delivery.Target == nil {
			return domain.SendResult{}, domain.AdapterError{Class: domain.Permanent, Code: "invalid_target"}
		}
		emoji := ""
		if delivery.Text != nil {
			emoji = delivery.Text.Text
		}
		err := c.waPort.SetOwnReaction(ctx, *delivery.Target, emoji, delivery.WhatsAppSendID)
		if err != nil {
			return domain.SendResult{}, err
		}
		return domain.SendResult{AcceptedAt: time.Now().UTC()}, nil

	default:
		return domain.SendResult{}, domain.AdapterError{Class: domain.Permanent, Code: "invalid_target"}
	}
}

func (c *Coordinator) resolveReplyTo(ctx context.Context, targetPlatform domain.Platform, targetChat string, content domain.TextContent) (domain.TextContent, bool, error) {
	if content.ReplyTo == nil {
		return content, false, nil
	}
	ref := *content.ReplyTo
	ref.Device = ""
	parts, err := c.store.FindParts(ctx, ref)
	if err != nil && !errors.Is(err, store.ErrNoWork) {
		return content, false, err
	}
	pending := errors.Is(err, store.ErrNoWork)
	if err == nil {
		state, stateErr := c.store.Message(ctx, ref)
		if stateErr != nil {
			return content, false, stateErr
		}
		sourceAvailable := false
		for _, part := range parts {
			if part.Ref == ref && !part.Deleted && !part.Retired {
				sourceAvailable = true
				break
			}
		}
		if sourceAvailable && !state.Tombstone {
			pending = true
			var fallback *domain.MessageRef
			for _, part := range parts {
				if part.Ref.Platform != targetPlatform {
					continue
				}
				if targetPlatform == domain.WhatsApp && part.Ref.Chat != targetChat {
					pending = false
					continue
				}
				if part.Deleted || part.Retired {
					pending = false
					continue
				}
				if part.Ref == ref || part.Index == 0 || part.Role == domain.RolePrimary {
					mapped := part.Ref
					content.ReplyTo = &mapped
					return content, false, nil
				}
				if fallback == nil {
					mapped := part.Ref
					fallback = &mapped
				}
			}
			if fallback != nil {
				content.ReplyTo = fallback
				return content, false, nil
			}
		}
	}
	content.ReplyTo = nil
	return *prependText(&content, "[Reply to an unavailable message]\n"), pending, nil
}

func (c *Coordinator) handleDeliveryError(ctx context.Context, d domain.Delivery, sendErr error, sendStarted bool, now time.Time) error {
	var adapterErr domain.AdapterError
	if !errors.As(sendErr, &adapterErr) {
		adapterErr = domain.AdapterError{
			Class: domain.Permanent,
			Cause: sendErr,
		}
	}

	if !sendStarted {
		if retryable(adapterErr) {
			delay := adapterErr.RetryAfter
			if delay <= 0 {
				delay = c.cfg.Runtime.RetryBase
			}
			if delay <= 0 {
				delay = time.Second
			}
			if c.cfg.Runtime.RetryMax > 0 && delay > c.cfg.Runtime.RetryMax {
				delay = c.cfg.Runtime.RetryMax
			}
			decision := domain.RecoveryDecision{
				State:       "pending",
				ErrorClass:  adapterErr.EffectiveClass(),
				AvailableAt: now.Add(delay),
			}
			return c.store.FailDelivery(ctx, d.ID, d.LeaseToken, decision, now)
		}

		state := "dead"
		if adapterErr.EffectiveClass() == domain.Permission {
			state = "blocked"
		}
		decision := domain.RecoveryDecision{
			State:      state,
			ErrorClass: adapterErr.EffectiveClass(),
		}
		return c.store.FailDelivery(ctx, d.ID, d.LeaseToken, decision, now)
	}

	if retryable(adapterErr) || adapterErr.EffectiveClass() == domain.Uncertain || adapterErr.MayHaveApplied {
		decision := domain.RecoveryDecision{
			State:      "uncertain",
			ErrorClass: domain.Uncertain,
		}
		if err := c.store.FailDelivery(ctx, d.ID, d.LeaseToken, decision, now); err != nil {
			return err
		}

		if !retryable(adapterErr) {
			c.notifyStuck(ctx, d, "uncertain", adapterErr)
		}
		return nil
	}
	if adapterErr.EffectiveClass() == domain.Permission {
		decision := domain.RecoveryDecision{
			State:      "blocked",
			ErrorClass: domain.Permission,
		}
		if err := c.store.FailDelivery(ctx, d.ID, d.LeaseToken, decision, now); err != nil {
			return err
		}
		c.notifyStuck(ctx, d, "blocked", adapterErr)
		return nil
	}

	decision := domain.RecoveryDecision{
		State:      "dead",
		ErrorClass: adapterErr.EffectiveClass(),
	}
	return c.store.FailDelivery(ctx, d.ID, d.LeaseToken, decision, now)
}

func (c *Coordinator) notifyStuck(ctx context.Context, d domain.Delivery, state string, adapterErr domain.AdapterError) {
	var chat store.Chat
	var err error
	if d.EchoActor != "" {
		chat, err = c.store.Chat(ctx, d.EchoActor)
	}
	if err != nil || chat.Topic == nil {

		chat, err = c.store.ChatByID(ctx, d.ChatID)
	}
	if err != nil || chat.Topic == nil {
		return
	}
	reason := adapterErr.Code
	if reason == "" {
		reason = string(adapterErr.EffectiveClass())
	}
	text := fmt.Sprintf("⚠️ Delivery %s needs attention (%s, %s). Use /status to see it, then /retry %s confirm or /bind message %s <message-id>.",
		d.OperationKey, state, reason, d.OperationKey, d.OperationKey)
	if _, err := c.tgPort.SendText(ctx, domain.SendTextRequest{
		OperationKey:  fmt.Sprintf("stuck:%d", d.ID),
		TelegramTopic: *chat.Topic,
		Content:       domain.TextContent{Text: text},
	}); err != nil {
		c.warn("could not report a stuck delivery", "delivery", d.ID, "state", state, "error", err)
	}
}

func retryable(e domain.AdapterError) bool {
	switch e.EffectiveClass() {
	case domain.Transient, domain.RateLimited:
		return true
	}
	return false
}
