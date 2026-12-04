package whatsapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

type rawEnvelope struct {
	ID        string `json:"id"`
	Chat      string `json:"chat"`
	Sender    string `json:"sender"`
	FromMe    bool   `json:"from_me"`
	Timestamp int64  `json:"timestamp"`
	Payload   []byte `json:"payload"`
}

type eventMetadata struct {
	Source    string `json:"source"`
	RawChat   string `json:"raw_chat,omitempty"`
	RawAuthor string `json:"raw_author,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Title     string `json:"title,omitempty"`
	Timer     uint32 `json:"timer_seconds,omitempty"`
	TargetID  string `json:"unresolved_target_id,omitempty"`
}

func (c *Client) canonical(ctx context.Context, jid types.JID) (types.JID, error) {
	jid = jid.ToNonAD()
	if jid.Server == types.HiddenUserServer && jid == c.device.LID.ToNonAD() && !c.device.GetJID().IsEmpty() {
		return c.device.GetJID().ToNonAD(), nil
	}
	if jid.Server == types.HiddenUserServer && c.device.LIDs != nil {
		pn, err := c.device.LIDs.GetPNForLID(privateContext(ctx), jid)
		if err != nil {
			return types.EmptyJID, adapterError(domain.Transient, "storage")
		}
		if !pn.IsEmpty() {
			return pn.ToNonAD(), nil
		}
	}
	return jid, nil
}

func (c *Client) canonicalString(ctx context.Context, addr string) string {
	jid, err := types.ParseJID(addr)
	if err != nil {
		return addr
	}
	if canonical, err := c.canonical(ctx, jid); err == nil {
		return canonical.String()
	}
	return jid.ToNonAD().String()
}

func (c *Client) NormalizeEvent(ctx context.Context, event any) ([]domain.Event, error) {
	switch e := event.(type) {
	case *events.Message:
		return c.normalizeMessage(ctx, e)
	case *events.HistorySync:
		if c.options.HistoryPolicy != "recent" {

			return nil, nil
		}
		return c.normalizeHistorySync(ctx, e)
	case *events.GroupInfo:
		return c.normalizeGroupInfo(ctx, e)
	case *events.CallOffer:
		return c.normalizeCallOffer(ctx, e)
	case *events.CallTerminate:
		return c.normalizeCallTerminate(ctx, e)
	default:
		return nil, nil
	}
}

func (c *Client) normalizeHistorySync(ctx context.Context, e *events.HistorySync) ([]domain.Event, error) {
	if e == nil {
		return nil, nil
	}
	data := e.Data
	if data == nil && e.Notification != nil && c.network != nil {
		var err error
		data, err = c.network.DownloadHistorySync(ctx, e.Notification, false)
		if err != nil || data == nil {
			return nil, err
		}
	}
	if data == nil {
		return nil, nil
	}

	var allEvents []domain.Event
	for _, conv := range data.GetConversations() {
		if conv == nil {
			continue
		}
		chatJID, err := types.ParseJID(conv.GetID())
		if err != nil {
			continue
		}
		switch chatJID.Server {
		case types.DefaultUserServer, types.HiddenUserServer, types.GroupServer:
		default:
			continue
		}
		c.rememberChat(chatJID.ToNonAD().String(), conv.GetName())
		messages := conv.GetMessages()
		if len(messages) == 0 {
			continue
		}

		sort.SliceStable(messages, func(i, j int) bool {
			mi := messages[i].GetMessage()
			mj := messages[j].GetMessage()
			if mi == nil || mj == nil {
				return mi != nil
			}
			ti := mi.GetMessageTimestamp()
			tj := mj.GetMessageTimestamp()
			if ti != tj {
				return ti < tj
			}
			return messages[i].GetMsgOrderID() < messages[j].GetMsgOrderID()
		})

		for _, hMsg := range messages {
			if hMsg == nil || hMsg.GetMessage() == nil || c.network == nil {
				continue
			}
			stubType := hMsg.GetMessage().GetMessageStubType()
			if stubType != 0 {
				stubText := ""
				switch stubType {
				case waWeb.WebMessageInfo_GROUP_PARTICIPANT_ADD:
					stubText = "ℹ️ [Система] Участник присоединился к группе"
				case waWeb.WebMessageInfo_GROUP_PARTICIPANT_REMOVE:
					stubText = "ℹ️ [Система] Участник покинул группу"
				case waWeb.WebMessageInfo_GROUP_PARTICIPANT_PROMOTE:
					stubText = "ℹ️ [Система] Участник назначен администратором"
				case waWeb.WebMessageInfo_GROUP_PARTICIPANT_DEMOTE:
					stubText = "ℹ️ [Система] Участник больше не администратор"
				case waWeb.WebMessageInfo_GROUP_CHANGE_SUBJECT:
					stubText = "ℹ️ [Система] Название группы обновлено"
				case waWeb.WebMessageInfo_GROUP_CHANGE_DESCRIPTION:
					stubText = "ℹ️ [Система] Описание группы обновлено"
				}
				if stubText != "" {
					ts := time.Unix(int64(hMsg.GetMessage().GetMessageTimestamp()), 0)
					id := hMsg.GetMessage().GetKey().GetID()
					sender := chatJID.String()
					if participant := hMsg.GetMessage().GetKey().GetParticipant(); participant != "" {
						sender = c.canonicalString(ctx, participant)
					}
					digest := sha256.Sum256([]byte(stubText))
					rawEnv, _ := json.Marshal(rawEnvelope{
						ID:        id,
						Chat:      chatJID.String(),
						Sender:    sender,
						Timestamp: ts.UnixMilli(),
						Payload:   []byte(stubText),
					})
					ref := domain.MessageRef{
						Platform: domain.WhatsApp,
						Chat:     chatJID.String(),
						Author:   sender,
						ID:       id,
						Device:   sender,
					}
					ev := domain.Event{
						Key:        chatJID.String() + "/" + sender + "/" + id,
						Source:     domain.WhatsApp,
						Kind:       domain.MessageCreate,
						Chat:       chatJID.String(),
						Actor:      sender,
						Target:     &ref,
						OccurredAt: ts,
						Raw:        rawEnv,
						Text:       &domain.TextContent{Text: stubText},
						Version: domain.SourceVersion{
							Kind:   "wa.system",
							Order:  ts.UnixMilli(),
							Tie:    id,
							Digest: hex.EncodeToString(digest[:]),
						},
					}
					meta, _ := json.Marshal(eventMetadata{
						Source:  "history-system",
						RawChat: chatJID.String(),
					})
					ev.Metadata = meta
					if ev.Validate() == nil {
						allEvents = append(allEvents, ev)
					}
					continue
				}
			}
			parsedMsg, err := c.network.ParseWebMessage(chatJID, hMsg.GetMessage())
			if err != nil || parsedMsg == nil {
				webMsg := hMsg.GetMessage()
				if webMsg != nil && webMsg.GetKey() != nil {
					senderJID := chatJID
					if webMsg.GetKey().GetFromMe() {
						senderJID = c.device.GetJID()
					} else if webMsg.GetParticipant() != "" {
						senderJID, _ = types.ParseJID(webMsg.GetParticipant())
					} else if webMsg.GetKey().GetParticipant() != "" {
						senderJID, _ = types.ParseJID(webMsg.GetKey().GetParticipant())
					}
					parsedMsg = &events.Message{
						Info: types.MessageInfo{
							MessageSource: types.MessageSource{
								Chat:     chatJID,
								Sender:   senderJID,
								IsFromMe: webMsg.GetKey().GetFromMe(),
								IsGroup:  chatJID.Server == types.GroupServer,
							},
							ID:        webMsg.GetKey().GetID(),
							PushName:  webMsg.GetPushName(),
							Timestamp: time.Unix(int64(webMsg.GetMessageTimestamp()), 0),
						},
						RawMessage:   webMsg.GetMessage(),
						SourceWebMsg: webMsg,
					}
				}
			}
			if parsedMsg == nil {
				continue
			}
			evs, err := c.normalizeMessage(ctx, parsedMsg)
			if err != nil {
				continue
			}
			allEvents = append(allEvents, evs...)
		}
	}
	return allEvents, nil
}

func unwrapMessage(raw *waE2E.Message) (*waE2E.Message, bool) {
	message := raw
	for range 16 {
		switch {
		case message.GetDeviceSentMessage().GetMessage() != nil:
			message = message.GetDeviceSentMessage().GetMessage()
		case message.GetEphemeralMessage().GetMessage() != nil:
			message = message.GetEphemeralMessage().GetMessage()
		case message.GetEditedMessage().GetMessage() != nil:
			message = message.GetEditedMessage().GetMessage()
		case message.GetViewOnceMessage().GetMessage() != nil || message.GetViewOnceMessageV2().GetMessage() != nil || message.GetViewOnceMessageV2Extension().GetMessage() != nil:
			return message, true
		default:
			return message, false
		}
	}
	return nil, false
}

func textContent(message *waE2E.Message) *domain.TextContent {
	if message.Conversation != nil {
		return &domain.TextContent{Text: message.GetConversation()}
	}
	if message.ExtendedTextMessage != nil {
		return &domain.TextContent{Text: message.GetExtendedTextMessage().GetText()}
	}
	return nil
}

func forwardContext(message *waE2E.Message) *waE2E.ContextInfo {
	switch {
	case message.GetExtendedTextMessage() != nil:
		return message.GetExtendedTextMessage().GetContextInfo()
	case message.GetImageMessage() != nil:
		return message.GetImageMessage().GetContextInfo()
	case message.GetVideoMessage() != nil:
		return message.GetVideoMessage().GetContextInfo()
	case message.GetAudioMessage() != nil:
		return message.GetAudioMessage().GetContextInfo()
	case message.GetDocumentMessage() != nil:
		return message.GetDocumentMessage().GetContextInfo()
	case message.GetStickerMessage() != nil:
		return message.GetStickerMessage().GetContextInfo()
	}
	return nil
}

func (c *Client) normalizeMessage(ctx context.Context, message *events.Message) ([]domain.Event, error) {
	if message == nil {
		return nil, adapterError(domain.Permanent, "invalid_target")
	}
	info := message.Info
	id := info.ID
	if message.SourceWebMsg != nil {
		id = message.SourceWebMsg.GetKey().GetID()
	}
	if !validID(id) || info.Chat.IsEmpty() || info.Sender.IsEmpty() {
		return nil, adapterError(domain.Permanent, "invalid_target")
	}
	switch info.Chat.Server {
	case types.DefaultUserServer, types.HiddenUserServer, types.GroupServer:
	default:
		return nil, nil
	}
	raw := message.RawMessage
	if raw == nil {
		raw = message.Message
	}
	if raw == nil || proto.Size(raw) > 700000 {
		return nil, adapterError(domain.Permanent, "invalid_target")
	}
	payload, err := proto.MarshalOptions{Deterministic: true}.Marshal(raw)
	if err != nil {
		return nil, adapterError(domain.Permanent, "invalid_target")
	}
	chat, err := c.canonical(ctx, info.Chat)
	if err != nil {
		return nil, err
	}
	author, err := c.canonical(ctx, info.Sender)
	if err != nil {
		return nil, err
	}

	privateRaw, err := json.Marshal(rawEnvelope{ID: id, Chat: chat.String(), Sender: author.String(), FromMe: info.IsFromMe, Timestamp: info.Timestamp.UnixMilli(), Payload: payload})
	if err != nil {
		return nil, adapterError(domain.Permanent, "invalid_target")
	}
	digest := sha256.Sum256(payload)

	ref := domain.MessageRef{Platform: domain.WhatsApp, Chat: chat.String(), Author: author.String(), ID: id, Device: author.String()}
	e := domain.Event{Key: chat.String() + "/" + author.String() + "/" + id, Source: domain.WhatsApp, Kind: domain.MessageCreate, Chat: chat.String(), Actor: author.String(), Target: &ref, OccurredAt: info.Timestamp, Raw: privateRaw, Version: domain.SourceVersion{Kind: "wa.message", Order: max(0, info.Timestamp.UnixMilli()), Tie: id, Digest: hex.EncodeToString(digest[:])}}
	metadata := eventMetadata{Source: "message", RawChat: chat.String(), RawAuthor: author.String()}
	body, viewOnce := unwrapMessage(raw)
	if viewOnce || message.IsViewOnce {
		e.Kind = "unsupported"
		metadata.Reason = "view-once"
		e.Raw, _ = json.Marshal(rawEnvelope{ID: id, Chat: chat.String(), Sender: author.String(), Timestamp: info.Timestamp.UnixMilli()})
	} else if body == nil {
		e.Kind = "unsupported"
		metadata.Reason = "wrapper-depth"
	} else if p := body.GetProtocolMessage(); p != nil && p.GetType() == waE2E.ProtocolMessage_MESSAGE_EDIT {
		target, err := c.targetFromKey(ctx, chat, info.Sender, p.GetKey())
		if err != nil {
			return nil, err
		}
		e.Kind, e.Target = domain.MessageEdit, target
		e.Version.Kind, e.Version.Order = "wa.edit", max(0, p.GetTimestampMS())
		e.OccurredAt = time.UnixMilli(e.Version.Order)
		e.Text = textContent(p.GetEditedMessage())
		if target == nil || e.Text == nil {
			e.Kind, metadata.Reason = "unsupported", "edit-target-or-type"
			metadata.TargetID = p.GetKey().GetID()
		}
	} else if p := body.GetProtocolMessage(); p != nil && p.GetType() == waE2E.ProtocolMessage_REVOKE {
		target, err := c.targetFromKey(ctx, chat, info.Sender, p.GetKey())
		if err != nil {
			return nil, err
		}
		e.Kind, e.Target = domain.MessageRevoke, target
		e.Version.Kind, e.Version.Order = "wa.revoke", max(0, p.GetTimestampMS())
		if p.GetTimestampMS() > 0 {
			e.OccurredAt = time.UnixMilli(p.GetTimestampMS())
		}
		if target == nil {
			e.Kind, metadata.Reason = "unsupported", "revoke-target"
			metadata.TargetID = p.GetKey().GetID()
		}
	} else if reaction := body.GetReactionMessage(); reaction != nil {
		target, err := c.targetFromKey(ctx, chat, info.Sender, reaction.GetKey())
		if err != nil {
			return nil, err
		}
		e.Kind, e.Target = domain.ReactionSet, target
		e.Version.Kind, e.Version.Order = "wa.reaction", max(0, reaction.GetSenderTimestampMS())
		e.OccurredAt = time.UnixMilli(e.Version.Order)
		e.Text = &domain.TextContent{Text: reaction.GetText()}
		if target == nil {
			e.Kind, metadata.Reason = "unsupported", "reaction-target"
			metadata.TargetID = reaction.GetKey().GetID()
		}
	} else if reaction := body.GetEncReactionMessage(); reaction != nil {
		target, err := c.targetFromKey(ctx, chat, info.Sender, reaction.GetTargetMessageKey())
		if err != nil {
			return nil, err
		}
		e.Kind, e.Target, metadata.Reason = "unsupported", target, "encrypted-reaction"
		metadata.TargetID = reaction.GetTargetMessageKey().GetID()
	} else if img := body.GetImageMessage(); img != nil {
		e.Kind = domain.MessageCreate
		metadata.Source = "photo"
		caption := img.GetCaption()
		e.Text = &domain.TextContent{Text: caption}
		e.Media = &domain.MediaRef{Kind: domain.MediaPhoto, MimeType: img.GetMimetype(), Caption: caption, Width: int(img.GetWidth()), Height: int(img.GetHeight()), Bytes: int64(img.GetFileLength())}
	} else if video := body.GetVideoMessage(); video != nil {
		e.Kind = domain.MessageCreate
		metadata.Source = "video"
		caption := video.GetCaption()
		e.Text = &domain.TextContent{Text: caption}
		kind := domain.MediaVideo
		if video.GetGifPlayback() {
			kind = domain.MediaAnimation
		}
		e.Media = &domain.MediaRef{Kind: kind, MimeType: video.GetMimetype(), Caption: caption, Duration: time.Duration(video.GetSeconds()) * time.Second, Width: int(video.GetWidth()), Height: int(video.GetHeight()), Bytes: int64(video.GetFileLength())}
	} else if audio := body.GetAudioMessage(); audio != nil {
		e.Kind = domain.MessageCreate
		metadata.Source = "audio"
		kind := domain.MediaAudio
		if audio.GetPTT() {
			kind = domain.MediaVoice
		}
		e.Media = &domain.MediaRef{Kind: kind, MimeType: audio.GetMimetype(), Duration: time.Duration(audio.GetSeconds()) * time.Second, Bytes: int64(audio.GetFileLength())}
		if audio.GetPTT() {
			e.Text = &domain.TextContent{Text: "🎤 Voice message"}
		}
	} else if doc := body.GetDocumentMessage(); doc != nil {
		e.Kind = domain.MessageCreate
		metadata.Source = "document"
		caption := doc.GetCaption()
		e.Text = &domain.TextContent{Text: caption}
		e.Media = &domain.MediaRef{Kind: domain.MediaDocument, MimeType: doc.GetMimetype(), FileName: doc.GetFileName(), Caption: caption, Bytes: int64(doc.GetFileLength())}
	} else if sticker := body.GetStickerMessage(); sticker != nil {
		e.Kind = domain.MessageCreate
		metadata.Source = "sticker"
		e.Media = &domain.MediaRef{Kind: domain.MediaSticker, MimeType: sticker.GetMimetype(), Width: int(sticker.GetWidth()), Height: int(sticker.GetHeight()), Bytes: int64(sticker.GetFileLength())}
		if sticker.GetIsAnimated() {
			e.Media.Kind = domain.MediaAnimation
			e.Media.MimeType = "image/webp"
		}
		e.Text = &domain.TextContent{Text: "🏷 Sticker"}
	} else {
		e.Text = textContent(body)
		if e.Text == nil && body.GetAlbumMessage() != nil {
			return nil, nil
		}
		if e.Text == nil {
			e.Kind, metadata.Reason = "unsupported", "message-type"
		}
	}
	if e.Kind == domain.MessageCreate && e.Media != nil && body != nil {
		e.Group, err = c.albumGroup(ctx, body.GetMessageContextInfo().GetMessageAssociation(), chat, author, info.IsFromMe)
		if err != nil {
			return nil, err
		}
	}
	if e.Kind == domain.MessageCreate && body != nil {
		info := forwardContext(body)
		reply, err := c.replyFromContext(ctx, chat, info)
		if err != nil {
			return nil, err
		}
		if reply != nil || info.GetIsForwarded() {
			if e.Text == nil {
				e.Text = &domain.TextContent{}
			}
			e.Text.ReplyTo = reply
			if info.GetIsForwarded() {
				e.Text.ForwardLabel = "Forwarded"
			}
		}
	}
	e.Metadata, _ = json.Marshal(metadata)
	if e.Validate() != nil {
		return nil, adapterError(domain.Permanent, "invalid_target")
	}
	return []domain.Event{e}, nil
}

func (c *Client) albumGroup(ctx context.Context, association *waE2E.MessageAssociation, chat, author types.JID, fromMe bool) (*domain.MessageGroup, error) {
	if association == nil || association.GetAssociationType() != waE2E.MessageAssociation_MEDIA_ALBUM {
		return nil, nil
	}
	key := association.GetParentMessageKey()
	if key == nil || !validID(key.GetID()) || (key.FromMe != nil && key.GetFromMe() != fromMe) {
		return nil, nil
	}
	if key.GetRemoteJID() != "" {
		remote, err := types.ParseJID(key.GetRemoteJID())
		if err != nil || remote.IsEmpty() {
			return nil, nil
		}
		remote, err = c.canonical(ctx, remote)
		if err != nil {
			return nil, err
		}
		if remote != chat {
			return nil, nil
		}
	}
	if key.GetParticipant() != "" {
		participant, err := types.ParseJID(key.GetParticipant())
		if err != nil || participant.IsEmpty() {
			return nil, nil
		}
		participant, err = c.canonical(ctx, participant)
		if err != nil {
			return nil, err
		}
		if participant != author {
			return nil, nil
		}
	} else if !(key.FromMe != nil && key.GetFromMe() && fromMe) && !(key.FromMe != nil && !key.GetFromMe() && !fromMe && chat == author) {
		return nil, nil
	}
	group := &domain.MessageGroup{ID: key.GetID(), Index: association.MessageIndex}
	if group.Validate() != nil {
		return nil, nil
	}
	return group, nil
}

func (c *Client) replyFromContext(ctx context.Context, chat types.JID, info *waE2E.ContextInfo) (*domain.MessageRef, error) {
	if info == nil || !validID(info.GetStanzaID()) || info.GetParticipant() == "" {
		return nil, nil
	}
	if info.GetRemoteJID() != "" {
		remote, err := types.ParseJID(info.GetRemoteJID())
		if err != nil || remote.IsEmpty() {
			return nil, nil
		}
		remote, err = c.canonical(ctx, remote)
		if err != nil {
			return nil, err
		}
		if remote != chat {
			return nil, nil
		}
	}
	participant, err := types.ParseJID(info.GetParticipant())
	if err != nil || participant.IsEmpty() || participant.User == "" || (participant.Server != types.DefaultUserServer && participant.Server != types.HiddenUserServer) {
		return nil, nil
	}
	participant, err = c.canonical(ctx, participant)
	if err != nil {
		return nil, err
	}
	if chat.Server != types.GroupServer {
		owner, err := c.canonical(ctx, c.device.GetJID())
		if err != nil {
			return nil, err
		}
		if participant != chat && participant != owner {
			return nil, nil
		}
	}
	ref := &domain.MessageRef{Platform: domain.WhatsApp, Chat: chat.String(), Author: participant.String(), ID: info.GetStanzaID(), Device: participant.String()}
	if ref.Validate() != nil {
		return nil, nil
	}
	return ref, nil
}

func (c *Client) targetFromKey(ctx context.Context, chat, actor types.JID, key *waCommon.MessageKey) (*domain.MessageRef, error) {
	if key == nil || !validID(key.GetID()) {
		return nil, nil
	}
	if key.GetRemoteJID() != "" {
		remote, err := types.ParseJID(key.GetRemoteJID())
		if err != nil {
			return nil, adapterError(domain.Permanent, "invalid_target")
		}
		remote, err = c.canonical(ctx, remote)
		if err != nil {
			return nil, err
		}
		if remote != chat {
			return nil, adapterError(domain.Permanent, "invalid_target")
		}
	}
	var sender types.JID
	var err error
	switch {
	case key.GetParticipant() != "":
		sender, err = types.ParseJID(key.GetParticipant())
	case key.GetFromMe():
		sender = c.device.GetJID()
	case chat.Server == types.DefaultUserServer || chat.Server == types.HiddenUserServer:
		sender = chat
	default:
		return nil, nil
	}
	if err != nil || sender.IsEmpty() {
		return nil, nil
	}
	canonical, err := c.canonical(ctx, sender)
	if err != nil {
		return nil, err
	}
	return &domain.MessageRef{Platform: domain.WhatsApp, Chat: chat.String(), Author: canonical.String(), ID: key.GetID(), Device: canonical.String()}, nil
}

func (c *Client) normalizeGroupInfo(ctx context.Context, e *events.GroupInfo) ([]domain.Event, error) {
	if e == nil || e.JID.IsEmpty() {
		return nil, nil
	}
	chatJID, err := c.canonical(ctx, e.JID)
	if err != nil {
		return nil, err
	}
	ts := e.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	actor := chatJID.String()
	if e.Sender != nil && !e.Sender.IsEmpty() {
		if a, err := c.canonical(ctx, *e.Sender); err == nil {
			actor = a.String()
		}
	}

	var messages []string
	for _, j := range e.Join {
		messages = append(messages, fmt.Sprintf("ℹ️ [Система] %s присоединился к группе", j.User))
	}
	for _, l := range e.Leave {
		messages = append(messages, fmt.Sprintf("ℹ️ [Система] %s покинул группу", l.User))
	}
	for _, p := range e.Promote {
		messages = append(messages, fmt.Sprintf("ℹ️ [Система] %s назначен администратором", p.User))
	}
	for _, d := range e.Demote {
		messages = append(messages, fmt.Sprintf("ℹ️ [Система] %s больше не администратор", d.User))
	}
	if e.Name != nil && e.Name.Name != "" {
		messages = append(messages, fmt.Sprintf("ℹ️ [Система] Название группы изменено на \"%s\"", e.Name.Name))
	}
	if e.Topic != nil && e.Topic.Topic != "" {
		messages = append(messages, fmt.Sprintf("ℹ️ [Система] Тема группы изменена: %s", e.Topic.Topic))
	}
	if e.Announce != nil {
		if e.Announce.IsAnnounce {
			messages = append(messages, "ℹ️ [Система] Сообщения могут отправлять только администраторы")
		} else {
			messages = append(messages, "ℹ️ [Система] Все участники могут отправлять сообщения")
		}
	}

	var events []domain.Event
	for i, msgText := range messages {
		id := fmt.Sprintf("sys-%d-%d", ts.UnixMilli(), i)
		digest := sha256.Sum256([]byte(msgText))
		rawEnv, _ := json.Marshal(rawEnvelope{
			ID:        id,
			Chat:      chatJID.String(),
			Sender:    actor,
			Timestamp: ts.UnixMilli(),
			Payload:   []byte(msgText),
		})
		ref := domain.MessageRef{
			Platform: domain.WhatsApp,
			Chat:     chatJID.String(),
			Author:   actor,
			ID:       id,
			Device:   actor,
		}
		ev := domain.Event{
			Key:        chatJID.String() + "/" + actor + "/" + id,
			Source:     domain.WhatsApp,
			Kind:       domain.MessageCreate,
			Chat:       chatJID.String(),
			Actor:      actor,
			Target:     &ref,
			OccurredAt: ts,
			Raw:        rawEnv,
			Text:       &domain.TextContent{Text: msgText},
			Version: domain.SourceVersion{
				Kind:   "wa.system",
				Order:  ts.UnixMilli() + int64(i),
				Tie:    id,
				Digest: hex.EncodeToString(digest[:]),
			},
		}
		meta, _ := json.Marshal(eventMetadata{
			Source:  "system",
			RawChat: chatJID.String(),
		})
		ev.Metadata = meta
		if ev.Validate() == nil {
			events = append(events, ev)
		}
	}
	return events, nil
}

func (c *Client) normalizeCallOffer(ctx context.Context, e *events.CallOffer) ([]domain.Event, error) {
	if e == nil {
		return nil, nil
	}
	caller := e.CallCreator
	if caller.IsEmpty() {
		caller = e.From
	}
	if caller.IsEmpty() {
		return nil, nil
	}
	canonicalCaller, err := c.canonical(ctx, caller)
	if err != nil {
		return nil, err
	}
	chatJID := canonicalCaller
	if !e.GroupJID.IsEmpty() {
		if g, err := c.canonical(ctx, e.GroupJID); err == nil {
			chatJID = g
		}
	}
	ts := e.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	id := e.CallID
	if id == "" {
		id = fmt.Sprintf("call-%d", ts.UnixMilli())
	}
	text := fmt.Sprintf("📞 Входящий звонок от %s", canonicalCaller.User)
	if !e.GroupJID.IsEmpty() {
		text = fmt.Sprintf("📞 Групповой звонок от %s", canonicalCaller.User)
	}
	digest := sha256.Sum256([]byte(text))
	rawEnv, _ := json.Marshal(rawEnvelope{
		ID:        id,
		Chat:      chatJID.String(),
		Sender:    canonicalCaller.String(),
		Timestamp: ts.UnixMilli(),
		Payload:   []byte(text),
	})
	ref := domain.MessageRef{
		Platform: domain.WhatsApp,
		Chat:     chatJID.String(),
		Author:   canonicalCaller.String(),
		ID:       id,
		Device:   canonicalCaller.String(),
	}
	ev := domain.Event{
		Key:        chatJID.String() + "/" + canonicalCaller.String() + "/" + id,
		Source:     domain.WhatsApp,
		Kind:       domain.MessageCreate,
		Chat:       chatJID.String(),
		Actor:      canonicalCaller.String(),
		Target:     &ref,
		OccurredAt: ts,
		Raw:        rawEnv,
		Text:       &domain.TextContent{Text: text},
		Version: domain.SourceVersion{
			Kind:   "wa.call",
			Order:  ts.UnixMilli(),
			Tie:    id,
			Digest: hex.EncodeToString(digest[:]),
		},
	}
	meta, _ := json.Marshal(eventMetadata{
		Source:  "call",
		RawChat: chatJID.String(),
	})
	ev.Metadata = meta
	if ev.Validate() == nil {
		return []domain.Event{ev}, nil
	}
	return nil, nil
}

func (c *Client) normalizeCallTerminate(ctx context.Context, e *events.CallTerminate) ([]domain.Event, error) {
	if e == nil {
		return nil, nil
	}
	caller := e.CallCreator
	if caller.IsEmpty() {
		caller = e.From
	}
	if caller.IsEmpty() {
		return nil, nil
	}
	canonicalCaller, err := c.canonical(ctx, caller)
	if err != nil {
		return nil, err
	}
	chatJID := canonicalCaller
	if !e.GroupJID.IsEmpty() {
		if g, err := c.canonical(ctx, e.GroupJID); err == nil {
			chatJID = g
		}
	}
	ts := e.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	id := e.CallID
	if id == "" {
		id = fmt.Sprintf("call-term-%d", ts.UnixMilli())
	}
	text := "📞 Звонок завершен"
	if e.Reason != "" {
		text = fmt.Sprintf("📞 Звонок завершен (%s)", e.Reason)
	}
	digest := sha256.Sum256([]byte(text))
	rawEnv, _ := json.Marshal(rawEnvelope{
		ID:        id,
		Chat:      chatJID.String(),
		Sender:    canonicalCaller.String(),
		Timestamp: ts.UnixMilli(),
		Payload:   []byte(text),
	})
	ref := domain.MessageRef{
		Platform: domain.WhatsApp,
		Chat:     chatJID.String(),
		Author:   canonicalCaller.String(),
		ID:       id,
		Device:   canonicalCaller.String(),
	}
	ev := domain.Event{
		Key:        chatJID.String() + "/" + canonicalCaller.String() + "/" + id,
		Source:     domain.WhatsApp,
		Kind:       domain.MessageCreate,
		Chat:       chatJID.String(),
		Actor:      canonicalCaller.String(),
		Target:     &ref,
		OccurredAt: ts,
		Raw:        rawEnv,
		Text:       &domain.TextContent{Text: text},
		Version: domain.SourceVersion{
			Kind:   "wa.call",
			Order:  ts.UnixMilli(),
			Tie:    id,
			Digest: hex.EncodeToString(digest[:]),
		},
	}
	meta, _ := json.Marshal(eventMetadata{
		Source:  "call",
		RawChat: chatJID.String(),
	})
	ev.Metadata = meta
	if ev.Validate() == nil {
		return []domain.Event{ev}, nil
	}
	return nil, nil
}
