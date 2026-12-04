package telegram

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/darkydtm/whatsgram/internal/config"
	"github.com/darkydtm/whatsgram/internal/domain"
	"github.com/darkydtm/whatsgram/internal/media"
	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

type Client struct {
	cfg         config.Telegram
	api         *bot.Bot
	http        *http.Client
	logger      *slog.Logger
	limiter     *rateLimiter
	mu          sync.RWMutex
	botID       int64
	botUsername string
	ready       bool
	readyAt     time.Time
	parts       PartStore
	admission   BatchStore
	pollOptions PollOptions
	polling     bool
}

func (*Client) Format(s fmt.State, _ rune) { io.WriteString(s, "TelegramClient[redacted]") }
func (*Client) LogValue() slog.Value       { return slog.StringValue("TelegramClient[redacted]") }

func adapterError(class domain.ErrorClass, code string) error {
	return domain.AdapterError{Class: class, Code: code, MayHaveApplied: class == domain.Uncertain}
}

func New(cfg config.Telegram, client *http.Client, logger *slog.Logger) (*Client, error) {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "https" && !(cfg.LocalAPI && u.Scheme == "http")) || u.User != nil || u.RawQuery != "" || u.Fragment != "" || cfg.ChatID >= 0 || len(cfg.AllowedUserIDs) == 0 {
		return nil, adapterError(domain.Permanent, "invalid_target")
	}
	cfg.Endpoint = strings.TrimRight(cfg.Endpoint, "/")
	cfg.AllowedUserIDs = append([]int64(nil), cfg.AllowedUserIDs...)
	for _, id := range cfg.AllowedUserIDs {
		if id <= 0 {
			return nil, adapterError(domain.Permanent, "invalid_target")
		}
	}
	if client == nil {
		client = &http.Client{}
	}
	cloned := *client
	cloned.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if cloned.Timeout <= 0 || cloned.Timeout > 35*time.Second {
		cloned.Timeout = 35 * time.Second
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	c := &Client{cfg: cfg, http: &cloned, logger: logger, limiter: newRateLimiter(cfg.LocalAPI)}
	c.api, err = bot.New(cfg.Token.Reveal(), bot.WithSkipGetMe(), bot.WithServerURL(cfg.Endpoint), bot.WithHTTPClient(20*time.Second, boundedClient{&cloned}), bot.WithErrorsHandler(func(error) {}), bot.WithDebugHandler(func(string, ...any) {}))
	if err != nil {
		return nil, adapterError(domain.Permanent, "invalid_target")
	}
	return c, nil
}

func (c *Client) SetLimiterIntervals(minInterval, chatInterval time.Duration) {
	if c.limiter != nil {
		c.limiter.setIntervals(minInterval, chatInterval)
	}
}

func (c *Client) Initialize(ctx context.Context) error {
	if err := c.handshake(ctx); err != nil {
		c.mu.Lock()
		c.ready = false
		c.mu.Unlock()
		return err
	}
	if err := c.verifyRights(ctx); err != nil {
		c.mu.Lock()
		c.ready = false
		c.mu.Unlock()
		return err
	}
	c.mu.Lock()
	c.ready, c.readyAt = true, time.Now()
	c.mu.Unlock()
	return nil
}

func (c *Client) handshake(ctx context.Context) error {
	c.mu.RLock()
	id, username, fresh := c.botID, c.botUsername, !c.readyAt.IsZero() && time.Since(c.readyAt) < identityTTL
	c.mu.RUnlock()
	if fresh && id > 0 && username != "" {
		return nil
	}
	_ = c.limiter.wait(ctx, false)
	me, err := c.api.GetMe(ctx)
	c.limiter.recordError(err)
	if err != nil {
		return classify(ctx, err, false)
	}
	if me == nil || !me.IsBot || me.ID <= 0 {
		return adapterError(domain.Permanent, "invalid_target")
	}
	_ = c.limiter.wait(ctx, false)
	chat, err := c.api.GetChat(ctx, &bot.GetChatParams{ChatID: c.cfg.ChatID})
	c.limiter.recordError(err)
	if err != nil {
		return classify(ctx, err, false)
	}
	if chat == nil || chat.ID != c.cfg.ChatID || chat.Type != models.ChatTypeSupergroup || !chat.IsForum {
		return adapterError(domain.Permission, "permission_denied")
	}
	c.mu.Lock()
	c.botID, c.botUsername = me.ID, me.Username
	c.mu.Unlock()
	return nil
}

func (c *Client) verifyRights(ctx context.Context) error {
	c.mu.RLock()
	botID := c.botID
	c.mu.RUnlock()
	if botID <= 0 {
		return adapterError(domain.Permission, "not_connected")
	}
	_ = c.limiter.wait(ctx, false)
	member, err := c.api.GetChatMember(ctx, &bot.GetChatMemberParams{ChatID: c.cfg.ChatID, UserID: botID})
	c.limiter.recordError(err)
	if err != nil {
		return classify(ctx, err, false)
	}
	if member == nil || member.Administrator == nil || member.Administrator.User.ID != botID || !member.Administrator.CanManageTopics || !member.Administrator.CanDeleteMessages {
		return adapterError(domain.Permission, "permission_denied")
	}
	return nil
}

func (c *Client) BotUsername() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.botUsername
}

func (c *Client) identity() (int64, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.ready {
		return 0, adapterError(domain.Permission, "not_connected")
	}
	return c.botID, nil
}

func (c *Client) ensureIdentity(ctx context.Context) (int64, error) {
	c.mu.RLock()
	id, ready, readyAt := c.botID, c.ready, c.readyAt
	c.mu.RUnlock()
	if ready && time.Since(readyAt) < identityTTL {
		return id, nil
	}
	if err := c.Initialize(ctx); err != nil {
		return 0, err
	}
	return c.identity()
}

func toTelegramEntities(entities []domain.TextEntity) []models.MessageEntity {
	if len(entities) == 0 {
		return nil
	}
	res := make([]models.MessageEntity, len(entities))
	for i, ent := range entities {
		res[i] = models.MessageEntity{
			Type:   models.MessageEntityType(ent.Kind),
			Offset: ent.StartUTF16,
			Length: ent.LengthUTF16,
			URL:    ent.URL,
		}
	}
	return res
}

func (c *Client) validTarget(topic domain.TopicRef) bool {
	if topic.ThreadID < 0 || topic.Generation < 0 {
		return false
	}
	if topic.ChatID == c.cfg.ChatID {
		return true
	}
	if topic.ChatID <= 0 || topic.ThreadID != 0 {
		return false
	}
	for _, id := range c.cfg.AllowedUserIDs {
		if id == topic.ChatID {
			return true
		}
	}
	return false
}

func (c *Client) SendText(ctx context.Context, request domain.SendTextRequest) (domain.SendResult, error) {
	if !c.validTarget(request.TelegramTopic) || request.Content.Validate() != nil || utf16Length(request.Content.Text) == 0 || utf16Length(request.Content.Text) > maxTextUnits {
		return domain.SendResult{}, adapterError(domain.Permanent, "invalid_target")
	}
	id, err := c.ensureIdentity(ctx)
	if err != nil {
		return domain.SendResult{}, err
	}
	chatID := request.TelegramTopic.ChatID
	params := &bot.SendMessageParams{
		ChatID:          chatID,
		MessageThreadID: int(request.TelegramTopic.ThreadID),
		Text:            request.Content.Text,
		Entities:        toTelegramEntities(request.Content.Entities),
	}
	if ref := request.Content.ReplyTo; ref != nil {
		chat, message, err := c.target(*ref)
		if err != nil || chat != chatID {
			return domain.SendResult{}, adapterError(domain.Permanent, "invalid_target")
		}
		params.ReplyParameters = &models.ReplyParameters{MessageID: message, AllowSendingWithoutReply: true}
	}
	if err := ctx.Err(); err != nil {
		return domain.SendResult{}, err
	}
	if err := c.verifyRights(ctx); err != nil {
		c.mu.Lock()
		c.ready = false
		c.mu.Unlock()
		return domain.SendResult{}, err
	}
	if err := c.limiter.wait(ctx, true); err != nil {
		return domain.SendResult{}, err
	}
	message, err := c.api.SendMessage(ctx, params)
	c.limiter.recordError(err)
	if err != nil {
		return domain.SendResult{}, classify(ctx, err, true)
	}
	if message == nil || message.ID <= 0 || message.Chat.ID != chatID || message.From == nil || message.From.ID != id || (params.MessageThreadID > 0 && message.MessageThreadID != params.MessageThreadID) {
		return domain.SendResult{}, adapterError(domain.Uncertain, "uncertain")
	}
	part := domain.DeliveredPart{Ref: domain.MessageRef{Platform: domain.Telegram, Chat: strconv.FormatInt(chatID, 10), Author: strconv.FormatInt(id, 10), ID: strconv.Itoa(message.ID)}, Role: domain.RolePrimary, BridgeOwned: true, Capabilities: domain.CanEditText | domain.CanDelete | domain.CanReact}
	return domain.SendResult{Parts: []domain.DeliveredPart{part}, AcceptedAt: time.Now().UTC()}, nil
}

func (c *Client) SendPhoto(ctx context.Context, request domain.SendPhotoRequest) (domain.SendResult, error) {
	if !c.validTarget(request.TelegramTopic) || len(request.Data) == 0 || len(request.Data) > maxPhotoBytes || utf16Length(request.Caption) > maxCaptionUnits {
		return domain.SendResult{}, adapterError(domain.Permanent, "invalid_target")
	}
	id, err := c.ensureIdentity(ctx)
	if err != nil {
		return domain.SendResult{}, err
	}
	filename := request.FileName
	if filename == "" {
		filename = "qrcode.png"
	}
	chatID := request.TelegramTopic.ChatID
	params := &bot.SendPhotoParams{
		ChatID:          chatID,
		MessageThreadID: int(request.TelegramTopic.ThreadID),
		Photo: &models.InputFileUpload{
			Filename: filename,
			Data:     bytes.NewReader(request.Data),
		},
		Caption:         request.Caption,
		CaptionEntities: toTelegramEntities(request.Entities),
	}
	if request.ReplyTo != nil {
		chat, message, err := c.target(*request.ReplyTo)
		if err != nil || chat != chatID {
			return domain.SendResult{}, adapterError(domain.Permanent, "invalid_target")
		}
		params.ReplyParameters = &models.ReplyParameters{MessageID: message, AllowSendingWithoutReply: true}
	}
	if err := ctx.Err(); err != nil {
		return domain.SendResult{}, err
	}
	if err := c.verifyRights(ctx); err != nil {
		c.mu.Lock()
		c.ready = false
		c.mu.Unlock()
		return domain.SendResult{}, err
	}
	if err := c.limiter.wait(ctx, true); err != nil {
		return domain.SendResult{}, err
	}
	message, err := c.api.SendPhoto(ctx, params)
	c.limiter.recordError(err)
	if err != nil {
		return domain.SendResult{}, classify(ctx, err, true)
	}
	if message == nil || message.ID <= 0 || message.Chat.ID != chatID || message.From == nil || message.From.ID != id || (params.MessageThreadID > 0 && message.MessageThreadID != params.MessageThreadID) {
		return domain.SendResult{}, adapterError(domain.Uncertain, "uncertain")
	}
	part := domain.DeliveredPart{Ref: domain.MessageRef{Platform: domain.Telegram, Chat: strconv.FormatInt(chatID, 10), Author: strconv.FormatInt(id, 10), ID: strconv.Itoa(message.ID)}, Role: domain.RolePrimary, BridgeOwned: true, Capabilities: domain.CanDelete | domain.CanReact | domain.CanEditCaption | domain.CanPin}
	return domain.SendResult{Parts: []domain.DeliveredPart{part}, AcceptedAt: time.Now().UTC()}, nil
}

const (
	maxUploadBytes = 50 * 1024 * 1024

	maxPhotoBytes = media.MaxTelegramPhotoSize

	maxTextUnits = 4096

	maxDownloadBytes = 20 * 1024 * 1024

	maxCaptionUnits = 1024

	identityTTL = 10 * time.Minute
)

func utf16Length(text string) int {
	n := 0
	for _, r := range text {
		if r > 0xFFFF {
			n += 2
			continue
		}
		n++
	}
	return n
}

func extensionFor(mime string) string {
	switch {
	case strings.Contains(mime, "mp4"):
		return ".mp4"
	case strings.Contains(mime, "webp"):
		return ".webp"
	case strings.Contains(mime, "jpeg"), strings.Contains(mime, "jpg"):
		return ".jpg"
	case strings.Contains(mime, "png"):
		return ".png"
	case strings.Contains(mime, "ogg"), strings.Contains(mime, "opus"):
		return ".ogg"
	case strings.Contains(mime, "mpeg"), strings.Contains(mime, "mp3"):
		return ".mp3"
	case strings.Contains(mime, "pdf"):
		return ".pdf"
	}
	return ""
}

func (c *Client) SendMedia(ctx context.Context, request domain.SendMediaRequest) (domain.SendResult, error) {
	if request.TelegramTopic.ChatID != c.cfg.ChatID || request.TelegramTopic.ThreadID < 0 || request.TelegramTopic.Generation < 0 || !request.Media.Kind.Valid() || request.Media.Kind == domain.MediaPhoto || len(request.Data) == 0 || len(request.Data) > maxUploadBytes || utf16Length(request.Media.Caption) > maxCaptionUnits {
		return domain.SendResult{}, adapterError(domain.Permanent, "invalid_target")
	}
	if err := ctx.Err(); err != nil {
		return domain.SendResult{}, err
	}
	id, err := c.ensureIdentity(ctx)
	if err != nil {
		return domain.SendResult{}, err
	}
	if err := c.verifyRights(ctx); err != nil {
		c.mu.Lock()
		c.ready = false
		c.mu.Unlock()
		return domain.SendResult{}, err
	}
	var reply *models.ReplyParameters
	if request.ReplyTo != nil {
		chat, message, err := c.target(*request.ReplyTo)
		if err != nil || chat != request.TelegramTopic.ChatID {
			return domain.SendResult{}, adapterError(domain.Permanent, "invalid_target")
		}
		reply = &models.ReplyParameters{MessageID: message, AllowSendingWithoutReply: true}
	}
	filename := request.Media.FileName
	if filename == "" {
		filename = "file" + extensionFor(request.Media.MimeType)
	}
	upload := &models.InputFileUpload{Filename: filename, Data: bytes.NewReader(request.Data)}
	thread := int(request.TelegramTopic.ThreadID)
	caption := request.Media.Caption
	entities := toTelegramEntities(request.Entities)
	if err := c.limiter.wait(ctx, true); err != nil {
		return domain.SendResult{}, err
	}
	var message *models.Message
	switch request.Media.Kind {
	case domain.MediaVideo:
		message, err = c.api.SendVideo(ctx, &bot.SendVideoParams{ChatID: c.cfg.ChatID, MessageThreadID: thread, ReplyParameters: reply, Video: upload, Caption: caption, CaptionEntities: entities, Duration: int(request.Media.Duration.Seconds()), Width: request.Media.Width, Height: request.Media.Height, SupportsStreaming: true})
	case domain.MediaAnimation:
		message, err = c.api.SendAnimation(ctx, &bot.SendAnimationParams{ChatID: c.cfg.ChatID, MessageThreadID: thread, ReplyParameters: reply, Animation: upload, Caption: caption, CaptionEntities: entities, Duration: int(request.Media.Duration.Seconds()), Width: request.Media.Width, Height: request.Media.Height})
	case domain.MediaVoice:
		message, err = c.api.SendVoice(ctx, &bot.SendVoiceParams{ChatID: c.cfg.ChatID, MessageThreadID: thread, ReplyParameters: reply, Voice: upload, Caption: caption, CaptionEntities: entities, Duration: int(request.Media.Duration.Seconds())})
	case domain.MediaAudio:
		message, err = c.api.SendAudio(ctx, &bot.SendAudioParams{ChatID: c.cfg.ChatID, MessageThreadID: thread, ReplyParameters: reply, Audio: upload, Caption: caption, CaptionEntities: entities, Duration: int(request.Media.Duration.Seconds())})
	case domain.MediaSticker:
		message, err = c.api.SendSticker(ctx, &bot.SendStickerParams{ChatID: c.cfg.ChatID, MessageThreadID: thread, ReplyParameters: reply, Sticker: upload})
	default:
		message, err = c.api.SendDocument(ctx, &bot.SendDocumentParams{ChatID: c.cfg.ChatID, MessageThreadID: thread, ReplyParameters: reply, Document: upload, Caption: caption, CaptionEntities: entities})
	}
	c.limiter.recordError(err)
	if err != nil {
		return domain.SendResult{}, classify(ctx, err, true)
	}
	if message == nil || message.ID <= 0 || message.Chat.ID != c.cfg.ChatID || message.From == nil || message.From.ID != id || (thread > 0 && message.MessageThreadID != thread) {
		return domain.SendResult{}, adapterError(domain.Uncertain, "uncertain")
	}
	part := domain.DeliveredPart{
		Ref:          domain.MessageRef{Platform: domain.Telegram, Chat: strconv.FormatInt(c.cfg.ChatID, 10), Author: strconv.FormatInt(id, 10), ID: strconv.Itoa(message.ID)},
		Role:         domain.RolePrimary,
		BridgeOwned:  true,
		Capabilities: domain.CanDelete | domain.CanReact | domain.CanEditCaption | domain.CanPin,
	}
	if request.Media.Kind == domain.MediaSticker {

		part.Capabilities = domain.CanDelete | domain.CanReact | domain.CanPin
	}
	return domain.SendResult{Parts: []domain.DeliveredPart{part}, AcceptedAt: time.Now().UTC()}, nil
}

// ponytail: serialize buffered group uploads; use a weighted budget if throughput matters.
var mediaGroupUploadSlot = make(chan struct{}, 1)

func (c *Client) SendMediaGroup(ctx context.Context, request domain.SendMediaGroupRequest) (domain.SendMediaGroupResult, error) {
	invalid := func() (domain.SendMediaGroupResult, error) {
		return domain.SendMediaGroupResult{}, adapterError(domain.Permanent, "invalid_target")
	}
	if request.TelegramTopic.ChatID != c.cfg.ChatID || !c.validTarget(request.TelegramTopic) || len(request.Items) < 2 || len(request.Items) > 10 {
		return invalid()
	}
	params := &bot.SendMediaGroupParams{ChatID: c.cfg.ChatID, MessageThreadID: int(request.TelegramTopic.ThreadID)}
	memberIDs := make(map[string]bool, len(request.Items))
	var groupKind domain.MediaKind
	var replyID int
	total := 0
	for i, item := range request.Items {
		kind := item.Media.Kind
		category := kind
		if kind == domain.MediaPhoto || kind == domain.MediaVideo {
			category = domain.MediaPhoto
		} else if kind != domain.MediaAudio && kind != domain.MediaDocument {
			return invalid()
		}
		if i == 0 {
			groupKind = category
		}
		limit := maxUploadBytes
		if kind == domain.MediaPhoto {
			limit = maxPhotoBytes
		}
		if category != groupKind || item.MemberID == "" || len(item.MemberID) > 512 || memberIDs[item.MemberID] || item.Media.Validate() != nil || len(item.Data) == 0 || len(item.Data) > limit || utf16Length(item.Media.Caption) > maxCaptionUnits || (domain.TextContent{Text: item.Media.Caption, Entities: item.Entities}).Validate() != nil {
			return invalid()
		}
		memberIDs[item.MemberID] = true
		total += len(item.Data)
		currentReply := 0
		if item.ReplyTo != nil {
			chat, message, err := c.target(*item.ReplyTo)
			if err != nil || chat != c.cfg.ChatID {
				return invalid()
			}
			currentReply = message
		}
		if i == 0 {
			replyID = currentReply
		} else if currentReply != replyID {
			return invalid()
		}
		filename := filepath.Base(item.Media.FileName)
		if filename == "." || filename == "" {
			filename = "file" + extensionFor(item.Media.MimeType)
		}
		name := fmt.Sprintf("media%d-%s", i, filename)
		attachment := bytes.NewReader(item.Data)
		mediaName := "attach://" + name
		entities := toTelegramEntities(item.Entities)
		switch kind {
		case domain.MediaPhoto:
			params.Media = append(params.Media, &models.InputMediaPhoto{Media: mediaName, MediaAttachment: attachment, Caption: item.Media.Caption, CaptionEntities: entities})
		case domain.MediaVideo:
			params.Media = append(params.Media, &models.InputMediaVideo{Media: mediaName, MediaAttachment: attachment, Caption: item.Media.Caption, CaptionEntities: entities, Duration: int(item.Media.Duration.Seconds()), Width: item.Media.Width, Height: item.Media.Height, SupportsStreaming: true})
		case domain.MediaAudio:
			params.Media = append(params.Media, &models.InputMediaAudio{Media: mediaName, MediaAttachment: attachment, Caption: item.Media.Caption, CaptionEntities: entities, Duration: int(item.Media.Duration.Seconds())})
		case domain.MediaDocument:
			params.Media = append(params.Media, &models.InputMediaDocument{Media: mediaName, MediaAttachment: attachment, Caption: item.Media.Caption, CaptionEntities: entities})
		}
	}
	if total > maxUploadBytes {
		return domain.SendMediaGroupResult{}, adapterError(domain.Transient, "media_group_too_large")
	}
	if replyID != 0 {
		params.ReplyParameters = &models.ReplyParameters{MessageID: replyID, AllowSendingWithoutReply: true}
	}
	if err := ctx.Err(); err != nil {
		return domain.SendMediaGroupResult{}, err
	}
	id, err := c.ensureIdentity(ctx)
	if err != nil {
		return domain.SendMediaGroupResult{}, err
	}
	if err := c.verifyRights(ctx); err != nil {
		c.mu.Lock()
		c.ready = false
		c.mu.Unlock()
		return domain.SendMediaGroupResult{}, err
	}
	select {
	case mediaGroupUploadSlot <- struct{}{}:
	case <-ctx.Done():
		return domain.SendMediaGroupResult{}, ctx.Err()
	}
	defer func() { <-mediaGroupUploadSlot }()
	if err := c.limiter.wait(ctx, true); err != nil {
		return domain.SendMediaGroupResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return domain.SendMediaGroupResult{}, err
	}
	messages, err := c.api.SendMediaGroup(ctx, params)
	c.limiter.recordError(err)
	if err != nil {
		return domain.SendMediaGroupResult{}, classify(ctx, err, true)
	}
	uncertain := func() (domain.SendMediaGroupResult, error) {
		return domain.SendMediaGroupResult{}, adapterError(domain.Uncertain, "uncertain")
	}
	if len(messages) != len(request.Items) {
		return uncertain()
	}
	seen := make(map[int]bool, len(messages))
	for _, message := range messages {
		if message == nil || message.ID <= 0 || seen[message.ID] || message.Chat.ID != c.cfg.ChatID || message.From == nil || message.From.ID != id || (params.MessageThreadID > 0 && message.MessageThreadID != params.MessageThreadID) {
			return uncertain()
		}
		seen[message.ID] = true
	}
	result := domain.SendMediaGroupResult{AcceptedAt: time.Now().UTC(), Parts: make([]domain.SendMediaGroupPart, len(messages))}
	for i, message := range messages {
		result.Parts[i] = domain.SendMediaGroupPart{MemberID: request.Items[i].MemberID, Part: domain.DeliveredPart{
			Ref:  domain.MessageRef{Platform: domain.Telegram, Chat: strconv.FormatInt(c.cfg.ChatID, 10), Author: strconv.FormatInt(id, 10), ID: strconv.Itoa(message.ID)},
			Role: domain.RolePrimary, BridgeOwned: true, Capabilities: domain.CanDelete | domain.CanReact | domain.CanEditCaption | domain.CanPin,
		}}
	}
	return result, nil
}

func (c *Client) Pin(ctx context.Context, ref domain.MessageRef, pinned bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	chat, message, err := c.target(ref)
	if err != nil {
		return err
	}
	if chat != c.cfg.ChatID || message <= 0 {
		return adapterError(domain.Permanent, "invalid_target")
	}
	if _, err := c.ensureIdentity(ctx); err != nil {
		return err
	}
	if err := c.verifyRights(ctx); err != nil {
		c.mu.Lock()
		c.ready = false
		c.mu.Unlock()
		return err
	}
	if err := c.limiter.wait(ctx, false); err != nil {
		return err
	}
	var callErr error
	if pinned {
		_, callErr = c.api.PinChatMessage(ctx, &bot.PinChatMessageParams{ChatID: chat, MessageID: message, DisableNotification: true})
	} else {
		_, callErr = c.api.UnpinChatMessage(ctx, &bot.UnpinChatMessageParams{ChatID: chat, MessageID: message})
	}
	c.limiter.recordError(callErr)
	if callErr != nil {
		return classify(ctx, callErr, true)
	}
	return nil
}

func (c *Client) DownloadFile(ctx context.Context, fileID string) ([]byte, error) {
	if ctx == nil || fileID == "" {
		return nil, adapterError(domain.Permanent, "invalid_target")
	}
	if _, err := c.ensureIdentity(ctx); err != nil {
		return nil, err
	}
	file, err := c.api.GetFile(ctx, &bot.GetFileParams{FileID: fileID})
	if err != nil {
		return nil, classify(ctx, err, false)
	}
	if file == nil || file.FilePath == "" {
		return nil, adapterError(domain.Permanent, "invalid_target")
	}
	fileURL := c.cfg.Endpoint + "/file/bot" + c.cfg.Token.Reveal() + "/" + file.FilePath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fileURL, nil)
	if err != nil {
		return nil, classify(ctx, err, false)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, classify(ctx, err, false)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, adapterError(domain.Transient, "download_failed")
	}

	if resp.ContentLength > maxDownloadBytes {
		return nil, adapterError(domain.Permanent, "file_too_large")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDownloadBytes+1))
	if err != nil {
		return nil, classify(ctx, err, false)
	}
	if int64(len(body)) > maxDownloadBytes {
		return nil, adapterError(domain.Permanent, "file_too_large")
	}
	return body, nil
}

func (c *Client) target(ref domain.MessageRef) (int64, int, error) {
	chat, e1 := strconv.ParseInt(ref.Chat, 10, 64)
	message, e2 := strconv.Atoi(ref.ID)
	author, e3 := strconv.ParseInt(ref.Author, 10, 64)
	if ref.Validate() != nil || ref.Platform != domain.Telegram || e1 != nil || e2 != nil || e3 != nil || chat != c.cfg.ChatID || message <= 0 || author <= 0 || strconv.FormatInt(chat, 10) != ref.Chat || strconv.Itoa(message) != ref.ID || strconv.FormatInt(author, 10) != ref.Author {
		return 0, 0, adapterError(domain.Permanent, "invalid_target")
	}
	return chat, message, nil
}
