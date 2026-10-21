package telegram

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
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

// Initialize performs the full handshake and records when it last succeeded.
// A failure leaves the client unready but never latched: the next call retries,
// where the previous version cleared ready at entry and could stay offline for
// good after a single 429.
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

// handshake resolves the bot identity and the forum chat. Both are immutable for
// the lifetime of the process, so they are cached: this removes two of the three
// API calls the old per-send Initialize made.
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

// verifyRights re-checks the admin rights the bridge depends on. Rights can be
// revoked at any moment, so this stays on the send path: it is the one check that
// must never be cached.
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

// ensureIdentity returns the bot identity, handshaking on demand. A single
// failed handshake must not latch the client permanently offline: the previous
// ready flag was cleared at the start of every Initialize and never restored
// unless a retry happened, so one 429 disabled outbound forever.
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

// validTarget reports whether a topic reference addresses either the configured
// forum (topics, negative chat id) or a direct message to an allowed user. Private
// replies are how a pairing secret reaches only its owner.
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
		params.ReplyParameters = &models.ReplyParameters{MessageID: message}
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
	// maxUploadBytes is the Bot API limit for a general upload.
	maxUploadBytes = 50 * 1024 * 1024
	// maxPhotoBytes is the multipart photo limit. Telegram documents 10 MB for
	// photos specifically and 50 MB for other files; sending a 20 MB JPEG as a photo
	// is refused at the API, so the local gate has to be the photo limit.
	maxPhotoBytes = media.MaxTelegramPhotoSize
	// maxTextUnits is the text limit in UTF-16 units.
	maxTextUnits = 4096
	// maxDownloadBytes is the Bot API getFile cap: a bot cannot download a larger
	// file, so a bigger response body means a misbehaving endpoint.
	maxDownloadBytes = 20 * 1024 * 1024
	// maxCaptionUnits is the caption limit in UTF-16 units.
	maxCaptionUnits = 1024
	// identityTTL bounds how long the cached bot identity and forum chat are
	// trusted. Both are immutable while the process runs, so re-fetching them on
	// every send tripled the API calls per message for no benefit.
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

// SendMedia sends any non-photo media to the configured forum topic. Photos keep
// their dedicated path because the Telegram photo endpoint applies its own
// compression rules.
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
		message, err = c.api.SendVideo(ctx, &bot.SendVideoParams{ChatID: c.cfg.ChatID, MessageThreadID: thread, Video: upload, Caption: caption, CaptionEntities: entities, Duration: int(request.Media.Duration.Seconds()), Width: request.Media.Width, Height: request.Media.Height, SupportsStreaming: true})
	case domain.MediaAnimation:
		message, err = c.api.SendAnimation(ctx, &bot.SendAnimationParams{ChatID: c.cfg.ChatID, MessageThreadID: thread, Animation: upload, Caption: caption, CaptionEntities: entities, Duration: int(request.Media.Duration.Seconds()), Width: request.Media.Width, Height: request.Media.Height})
	case domain.MediaVoice:
		message, err = c.api.SendVoice(ctx, &bot.SendVoiceParams{ChatID: c.cfg.ChatID, MessageThreadID: thread, Voice: upload, Caption: caption, CaptionEntities: entities, Duration: int(request.Media.Duration.Seconds())})
	case domain.MediaAudio:
		message, err = c.api.SendAudio(ctx, &bot.SendAudioParams{ChatID: c.cfg.ChatID, MessageThreadID: thread, Audio: upload, Caption: caption, CaptionEntities: entities, Duration: int(request.Media.Duration.Seconds())})
	case domain.MediaSticker:
		message, err = c.api.SendSticker(ctx, &bot.SendStickerParams{ChatID: c.cfg.ChatID, MessageThreadID: thread, Sticker: upload})
	default:
		message, err = c.api.SendDocument(ctx, &bot.SendDocumentParams{ChatID: c.cfg.ChatID, MessageThreadID: thread, Document: upload, Caption: caption, CaptionEntities: entities})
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
		// A sticker takes no caption, so it cannot advertise caption editing. It can
		// still be pinned and reacted to, which is what the flags now say.
		part.Capabilities = domain.CanDelete | domain.CanReact | domain.CanPin
	}
	return domain.SendResult{Parts: []domain.DeliveredPart{part}, AcceptedAt: time.Now().UTC()}, nil
}

// Pin pins or unpins a message the bridge delivered. Telegram refuses to pin a
// message the bot cannot see, so the error is surfaced rather than swallowed.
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
	// The Bot API refuses getFile for anything over 20 MiB, so a larger body can
	// only be a misbehaving endpoint. Read it with a cap instead of io.ReadAll:
	// an unbounded read lets that endpoint decide how much of this process's
	// memory to consume.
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
