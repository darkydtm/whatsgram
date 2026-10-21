package telegram

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/darkydtm/whatsgram/internal/config"
	"github.com/darkydtm/whatsgram/internal/domain"
	"github.com/go-telegram/bot/models"
)

const MaxUpdateBytes = 128 << 10

type Metadata struct {
	UpdateType    string          `json:"update_type"`
	Admission     string          `json:"admission"`
	Reason        string          `json:"reason,omitempty"`
	ThreadID      int64           `json:"thread_id,omitempty"`
	MessageID     int             `json:"message_id,omitempty"`
	PollID        string          `json:"poll_id,omitempty"`
	FileID        string          `json:"file_id,omitempty"`
	ForwardOrigin json.RawMessage `json:"forward_origin,omitempty"`
	Reply         json.RawMessage `json:"reply,omitempty"`
	Entities      json.RawMessage `json:"entities,omitempty"`
}

func Normalize(cfg config.Telegram, raw json.RawMessage, epoch string) (domain.Event, error) {
	var wire map[string]json.RawMessage
	if len(raw) == 0 || len(raw) > MaxUpdateBytes || epoch == "" || len(epoch) > 256 || json.Unmarshal(raw, &wire) != nil {
		return domain.Event{}, adapterError(domain.Permanent, "invalid_target")
	}
	var updateID int64
	if json.Unmarshal(wire["update_id"], &updateID) != nil || updateID < 0 {
		return domain.Event{}, adapterError(domain.Permanent, "invalid_target")
	}
	canonical, _ := json.Marshal(wire)
	sum := sha256.Sum256(canonical)
	e := domain.Event{Key: strconv.FormatInt(updateID, 10), Source: domain.Telegram, Kind: "telegram.unknown", Chat: "unresolved", Actor: "unresolved", OccurredAt: time.Unix(0, 0).UTC(), Raw: canonical, Version: domain.SourceVersion{Kind: "telegram.update", Tie: strconv.FormatInt(updateID, 10), Digest: hex.EncodeToString(sum[:]), StreamEpoch: epoch}}
	meta := Metadata{UpdateType: "unknown", Admission: "quarantined", Reason: "unsupported_update"}
	var update models.Update
	if json.Unmarshal(canonical, &update) != nil {
		e.Kind = "telegram.invalid"
		meta.Reason = "invalid_payload"
		return finish(e, meta), nil
	}
	message := update.Message
	field := "message"
	if update.EditedMessage != nil {
		message, field = update.EditedMessage, "edited_message"
	}
	if message != nil {
		meta.UpdateType = field
		meta.ThreadID = int64(message.MessageThreadID)
		meta.MessageID = message.ID
		e.TelegramThreadID = int64(message.MessageThreadID)
		if e.TelegramThreadID == 0 && message.ReplyToMessage != nil {
			if message.ReplyToMessage.MessageThreadID > 0 {
				e.TelegramThreadID = int64(message.ReplyToMessage.MessageThreadID)
			} else if message.ReplyToMessage.ForumTopicCreated != nil || message.ReplyToMessage.IsTopicMessage {
				e.TelegramThreadID = int64(message.ReplyToMessage.ID)
			}
		}
		if meta.ThreadID == 0 && e.TelegramThreadID > 0 {
			meta.ThreadID = e.TelegramThreadID
		}
		e.Chat = strconv.FormatInt(message.Chat.ID, 10)
		if message.From != nil && message.From.ID > 0 {
			e.Actor = strconv.FormatInt(message.From.ID, 10)
		}
		stamp := message.Date
		if field == "edited_message" {
			stamp = message.EditDate
		}
		if stamp >= 0 {
			e.Version.Order = int64(stamp)
			e.OccurredAt = time.Unix(int64(stamp), 0).UTC()
		}
		e.Version.Kind = "telegram.message"
		sum = sha256.Sum256(wire[field])
		e.Version.Digest = hex.EncodeToString(sum[:])
		meta.Reason = "unauthorized"
		e.Kind = "telegram.rejected"
		if message.Chat.ID == cfg.ChatID && message.From != nil && message.From.ID > 0 && !message.From.IsBot && message.SenderChat == nil && allowed(cfg, message.From.ID) {
			meta.Admission, meta.Reason = "allowed", ""
			e.Kind = "telegram.unsupported"
			if message.ID > 0 && stamp > 0 {
				e.Target = &domain.MessageRef{Platform: domain.Telegram, Chat: e.Chat, Author: e.Actor, ID: strconv.Itoa(message.ID)}
				if message.Text != "" {
					content := textContent(e.Chat, message, message.Text, message.Entities)
					e.Kind = messageCreateKind(field)
					e.Text = &content
				} else if len(message.Photo) > 0 {
					content := textContent(e.Chat, message, message.Caption, message.CaptionEntities)
					e.Kind = messageCreateKind(field)
					e.Text = &content
					meta.UpdateType = "photo"
					meta.FileID = message.Photo[len(message.Photo)-1].FileID
					e.Media = &domain.MediaRef{Kind: domain.MediaPhoto, MimeType: "image/jpeg", Bytes: int64(message.Photo[len(message.Photo)-1].FileSize), Width: message.Photo[len(message.Photo)-1].Width, Height: message.Photo[len(message.Photo)-1].Height}
				} else if media := mediaBody(message); media != nil {
					// Video, audio, voice, document, sticker and animation arrive as
					// their own bodies. They used to fall through to
					// "telegram.unsupported" and were quarantined, so nothing but text
					// and photos ever reached WhatsApp.
					content := textContent(e.Chat, message, message.Caption, message.CaptionEntities)
					e.Kind = messageCreateKind(field)
					e.Text = &content
					e.Media = media
					meta.UpdateType = string(media.Kind)
					meta.FileID = telegramFileID(message)
				}
			}
		}
		var native map[string]json.RawMessage
		_ = json.Unmarshal(wire[field], &native)
		meta.ForwardOrigin, meta.Reply, meta.Entities = native["forward_origin"], native["reply_to_message"], native["entities"]
		if meta.Admission == "allowed" && commandLike(message) {
			e.Kind, e.Text = "telegram.command", nil
		}
	} else {
		e, meta = normalizeState(cfg, update, e, meta)
	}
	result := finish(e, meta)
	if result.Validate() != nil {
		e.Kind, e.Target, e.Text = "telegram.invalid", nil, nil
		meta.Admission, meta.Reason = "quarantined", "invalid_payload"
		return finish(e, meta), nil
	}
	return result, nil
}

// commandLike reports whether an update is a bot command. A leading slash alone
// is not enough: "/dev/null is a path" is a sentence, not a command, and the old
// prefix test also stripped the photo off every captioned image whose caption
// began with a slash. Commands are recognised by a leading bot_command entity or
// by a leading slash whose first token contains no second slash.
// messageCreateKind reports the event kind a user message produces. An edited
// message becomes an edit; anything else is a create.
func messageCreateKind(field string) domain.EventKind {
	if field == "edited_message" {
		return domain.MessageEdit
	}
	return domain.MessageCreate
}

// textContent builds the text content for a message body: the text or caption it
// carries plus the entities that annotate it, rebased on that same string.
func textContent(chat string, message *models.Message, text string, entities []models.MessageEntity) domain.TextContent {
	content := domain.TextContent{Text: text}
	for _, entity := range entities {
		mention := ""
		if entity.User != nil {
			mention = strconv.FormatInt(entity.User.ID, 10)
		}
		content.Entities = append(content.Entities, domain.TextEntity{Kind: string(entity.Type), StartUTF16: entity.Offset, LengthUTF16: entity.Length, URL: entity.URL, Mention: mention})
	}
	if reply := message.ReplyToMessage; reply != nil && reply.From != nil && reply.From.ID > 0 && reply.ID > 0 && reply.Chat.ID == message.Chat.ID && reply.SenderChat == nil {
		content.ReplyTo = &domain.MessageRef{Platform: domain.Telegram, Chat: chat, Author: strconv.FormatInt(reply.From.ID, 10), ID: strconv.Itoa(reply.ID)}
	}
	return content
}

// mediaBody describes the media a message carries, if any. Telegram delivers each
// kind as its own field, and a message carries at most one of them.
func mediaBody(message *models.Message) *domain.MediaRef {
	switch {
	case message.Video != nil:
		return &domain.MediaRef{Kind: domain.MediaVideo, MimeType: message.Video.MimeType, FileName: message.Video.FileName, Duration: seconds(message.Video.Duration), Width: message.Video.Width, Height: message.Video.Height, Bytes: message.Video.FileSize}
	case message.Animation != nil:
		return &domain.MediaRef{Kind: domain.MediaAnimation, MimeType: message.Animation.MimeType, FileName: message.Animation.FileName, Duration: seconds(message.Animation.Duration), Width: message.Animation.Width, Height: message.Animation.Height, Bytes: message.Animation.FileSize}
	case message.VideoNote != nil:
		return &domain.MediaRef{Kind: domain.MediaVideo, MimeType: "video/mp4", Duration: seconds(message.VideoNote.Duration), Width: message.VideoNote.Length, Height: message.VideoNote.Length, Bytes: int64(message.VideoNote.FileSize)}
	case message.Voice != nil:
		return &domain.MediaRef{Kind: domain.MediaVoice, MimeType: message.Voice.MimeType, Duration: seconds(message.Voice.Duration), Bytes: message.Voice.FileSize}
	case message.Audio != nil:
		return &domain.MediaRef{Kind: domain.MediaAudio, MimeType: message.Audio.MimeType, FileName: message.Audio.FileName, Duration: seconds(message.Audio.Duration), Bytes: message.Audio.FileSize}
	case message.Sticker != nil:
		return &domain.MediaRef{Kind: domain.MediaSticker, MimeType: stickerMime(message.Sticker), Width: message.Sticker.Width, Height: message.Sticker.Height, Bytes: int64(message.Sticker.FileSize)}
	case message.Document != nil:
		return &domain.MediaRef{Kind: domain.MediaDocument, MimeType: documentMime(message.Document.MimeType), FileName: message.Document.FileName, Bytes: message.Document.FileSize}
	}
	return nil
}

// telegramFileID returns the file handle used to download the message media.
func telegramFileID(message *models.Message) string {
	switch {
	case message.Video != nil:
		return message.Video.FileID
	case message.Animation != nil:
		return message.Animation.FileID
	case message.VideoNote != nil:
		return message.VideoNote.FileID
	case message.Voice != nil:
		return message.Voice.FileID
	case message.Audio != nil:
		return message.Audio.FileID
	case message.Sticker != nil:
		return message.Sticker.FileID
	case message.Document != nil:
		return message.Document.FileID
	case len(message.Photo) > 0:
		return message.Photo[len(message.Photo)-1].FileID
	}
	return ""
}

// stickerMime reports the sticker format. Telegram serves WebP for static
// stickers and WebM for video ones, and the Bot API omits the mime type entirely.
func stickerMime(sticker *models.Sticker) string {
	if sticker.IsVideo {
		return "video/webm"
	}
	return "image/webp"
}

// documentMime keeps a declared type and otherwise falls back to an opaque one,
// which the adapters treat as a plain file.
func documentMime(mime string) string {
	if mime == "" {
		return "application/octet-stream"
	}
	return mime
}

func seconds(d int) time.Duration {
	return time.Duration(d) * time.Second
}

func commandLike(message *models.Message) bool {
	for _, entities := range [][]models.MessageEntity{message.Entities, message.CaptionEntities} {
		for _, entity := range entities {
			if entity.Type == models.MessageEntityTypeBotCommand && entity.Offset == 0 && entity.Length > 0 {
				return true
			}
		}
	}
	for _, text := range []string{message.Text, message.Caption} {
		trimmed := strings.TrimSpace(text)
		if !strings.HasPrefix(trimmed, "/") || len(trimmed) < 2 {
			continue
		}
		token := trimmed
		if idx := strings.IndexAny(token, " 	\r\n"); idx >= 0 {
			token = token[:idx]
		}
		if !strings.Contains(token[1:], "/") {
			return true
		}
	}
	return false
}

func normalizeState(cfg config.Telegram, update models.Update, e domain.Event, meta Metadata) (domain.Event, Metadata) {
	stamp := 0
	switch {
	case update.MessageReaction != nil:
		r := update.MessageReaction
		e.Kind, meta.UpdateType, meta.Reason = "telegram.reaction", "message_reaction", "mapping_required"
		e.Chat, meta.MessageID, stamp = strconv.FormatInt(r.Chat.ID, 10), r.MessageID, r.Date
		if r.User != nil && r.User.ID > 0 {
			e.Actor = strconv.FormatInt(r.User.ID, 10)
		}
		if r.Chat.ID != cfg.ChatID || r.User == nil || r.User.IsBot || r.ActorChat != nil || !allowed(cfg, r.User.ID) {
			e.Kind, meta.Reason = "telegram.rejected", "unauthorized"
		} else if r.User.ID != driver(cfg) {
			e.Kind, meta.Reason = "telegram.rejected", "account_driver_only"
		}
	case update.MessageReactionCount != nil:
		r := update.MessageReactionCount
		e.Kind, meta.UpdateType, meta.Reason = "telegram.reaction_count", "message_reaction_count", "aggregate_no_actor"
		e.Chat, meta.MessageID, stamp = strconv.FormatInt(r.Chat.ID, 10), r.MessageID, r.Date
		if r.Chat.ID != cfg.ChatID {
			e.Kind, meta.Reason = "telegram.rejected", "unauthorized"
		}
	case update.PollAnswer != nil:
		p := update.PollAnswer
		e.Kind, meta.UpdateType, meta.Reason, meta.PollID = "telegram.poll_answer", "poll_answer", "poll_scope_required", p.PollID
		if p.User != nil && p.User.ID > 0 {
			e.Actor = strconv.FormatInt(p.User.ID, 10)
		}
		if p.User == nil || p.User.IsBot || p.VoterChat != nil || !allowed(cfg, p.User.ID) {
			e.Kind, meta.Reason = "telegram.rejected", "unauthorized"
		} else if p.User.ID != driver(cfg) {
			e.Kind, meta.Reason = "telegram.rejected", "account_driver_only"
		}
	case update.Poll != nil:
		e.Kind, meta.UpdateType, meta.Reason, meta.PollID = "telegram.poll", "poll", "poll_scope_required", update.Poll.ID
	case update.MyChatMember != nil || update.ChatMember != nil:
		member := update.MyChatMember
		meta.UpdateType = "my_chat_member"
		if member == nil {
			member = update.ChatMember
			meta.UpdateType = "chat_member"
		}
		e.Kind, meta.Reason = "telegram.membership", "state_observation"
		e.Chat, e.Actor, stamp = strconv.FormatInt(member.Chat.ID, 10), strconv.FormatInt(member.From.ID, 10), member.Date
		if member.Chat.ID != cfg.ChatID {
			e.Kind, meta.Reason = "telegram.rejected", "unauthorized"
		}
	}
	if stamp > 0 {
		e.OccurredAt = time.Unix(int64(stamp), 0).UTC()
		e.Version.Order = int64(stamp)
	}
	return e, meta
}

func driver(cfg config.Telegram) int64 {
	var result int64
	for _, id := range cfg.AllowedUserIDs {
		if id > 0 && (result == 0 || id < result) {
			result = id
		}
	}
	return result
}

func allowed(cfg config.Telegram, id int64) bool {
	for _, allowedID := range cfg.AllowedUserIDs {
		if allowedID == id {
			return true
		}
	}
	return false
}

func finish(e domain.Event, meta Metadata) domain.Event {
	e.Metadata, _ = json.Marshal(meta)
	return e
}

// NormalizeFallback builds a quarantined event for an update the normalizer could
// not classify. It keeps the update id as the event key so the caller can still
// advance its offset, and it keeps the payload only as a redacted digest.
func NormalizeFallback(cfg config.Telegram, raw json.RawMessage, epoch, reason string) domain.Event {
	var wire map[string]json.RawMessage
	_ = json.Unmarshal(raw, &wire)
	updateID := int64(0)
	if id, ok := wire["update_id"]; ok {
		_ = json.Unmarshal(id, &updateID)
	}
	canonical, _ := json.Marshal(wire)
	sum := sha256.Sum256(canonical)
	return finish(domain.Event{
		Key:        strconv.FormatInt(updateID, 10),
		Source:     domain.Telegram,
		Kind:       domain.KindUnsupported,
		Chat:       "unresolved",
		Actor:      "unresolved",
		OccurredAt: time.Unix(0, 0).UTC(),
		Version:    domain.SourceVersion{Kind: "telegram.update", Tie: strconv.FormatInt(updateID, 10), Digest: hex.EncodeToString(sum[:]), StreamEpoch: epoch},
	}, Metadata{UpdateType: "unknown", Admission: "quarantined", Reason: reason})
}
