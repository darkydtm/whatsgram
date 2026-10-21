package coordinator

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/darkydtm/whatsgram/internal/domain"
	"github.com/darkydtm/whatsgram/internal/store"
	"github.com/darkydtm/whatsgram/internal/telegram"
)

// A video, voice note, document or sticker sent in a bound Telegram topic must
// reach WhatsApp. Normalize used to classify everything but text and photo as
// "telegram.unsupported", so the event was quarantined and nothing was sent.
func TestTelegramMediaReachesWhatsApp(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		kind domain.MediaKind
	}{
		{"video", `"video":{"file_id":"vid","file_unique_id":"u","width":640,"height":480,"duration":5,"mime_type":"video/mp4","file_size":2048}`, domain.MediaVideo},
		{"voice", `"voice":{"file_id":"voi","file_unique_id":"u","duration":3,"mime_type":"audio/ogg","file_size":512}`, domain.MediaVoice},
		{"audio", `"audio":{"file_id":"aud","file_unique_id":"u","duration":120,"mime_type":"audio/mpeg","file_size":4096}`, domain.MediaAudio},
		{"document", `"document":{"file_id":"doc","file_unique_id":"u","file_name":"a.pdf","mime_type":"application/pdf","file_size":8192}`, domain.MediaDocument},
		{"sticker", `"sticker":{"file_id":"stk","file_unique_id":"u","type":"regular","width":512,"height":512,"file_size":1024}`, domain.MediaSticker},
		{"animation", `"animation":{"file_id":"gif","file_unique_id":"u","width":320,"height":240,"duration":2,"mime_type":"video/mp4","file_size":3072}`, domain.MediaAnimation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			coord, st, _, waPort, _ := setupTestEnvironment(t)
			ctx := context.Background()

			// Bind the topic first: an unbound topic is unroutable by design.
			if err := st.DiscoverChat(ctx, domain.ChatCandidate{
				WhatsAppJID: "15550001111@s.whatsapp.net",
				Title:       "Alice",
				Source:      "discovery",
			}, coord.cfg.Telegram.ChatID); err != nil {
				t.Fatalf("discover chat: %v", err)
			}
			chat, err := st.Chat(ctx, "15550001111@s.whatsapp.net")
			if err != nil {
				t.Fatalf("chat: %v", err)
			}
			if err := st.BindTopic(ctx, "15550001111@s.whatsapp.net", domain.TopicRef{ChatID: coord.cfg.Telegram.ChatID, ThreadID: 5, Generation: chat.Generation + 1}); err != nil {
				t.Fatalf("bind topic: %v", err)
			}
			chat, _ = st.Chat(ctx, "15550001111@s.whatsapp.net")
			if chat.State != store.ChatActive || chat.Topic == nil {
				t.Fatalf("chat is not active and bound: %+v", chat)
			}

			// Normalize the real Bot API update, so the media body is parsed the
			// same way production parses it.
			raw := json.RawMessage(`{"update_id":77,"message":{"message_id":9,"message_thread_id":5,"date":100,"from":{"id":42},"chat":{"id":-10012345,"type":"supergroup"},"caption":"hi",` + tc.body + `}}`)
			event, err := telegram.Normalize(coord.cfg.Telegram, raw, "epoch1")
			if err != nil {
				t.Fatalf("normalize: %v", err)
			}
			if event.Media == nil || event.Media.Kind != tc.kind {
				t.Fatalf("normalize media = %#v, want %s (event kind %s)", event.Media, tc.kind, event.Kind)
			}
			if event.Text == nil || event.Text.Text != "hi" {
				t.Fatalf("caption lost: %#v", event.Text)
			}

			if _, err := st.Accept(ctx, event); err != nil {
				t.Fatalf("accept: %v", err)
			}
			if err := coord.StepInbox(ctx); err != nil {
				t.Fatalf("step inbox: %v", err)
			}

			// The coordinator planned a delivery; run it against the WhatsApp port.
			delivery, err := st.ClaimDelivery(ctx, event.OccurredAt.Add(1), 10e9)
			if err != nil {
				t.Fatalf("claim delivery: %v", err)
			}
			if delivery.Media == nil || delivery.Media.Kind != tc.kind {
				t.Fatalf("delivery media = %#v, want %s", delivery.Media, tc.kind)
			}
			var meta map[string]any
			if err := json.Unmarshal(delivery.RawPayload, &meta); err != nil {
				t.Fatalf("raw payload is not an envelope: %v", err)
			}
			if meta["file_id"] == nil || meta["file_id"] == "" {
				t.Fatalf("envelope lost the telegram file id: %s", delivery.RawPayload)
			}

			if _, err := coord.sendWhatsApp(ctx, delivery); err != nil {
				t.Fatalf("send to whatsapp: %v", err)
			}
			waPort.mu.Lock()
			sent := append([]domain.SendMediaRequest(nil), waPort.sentMedia...)
			waPort.mu.Unlock()
			if len(sent) != 1 {
				t.Fatalf("media sends = %d, want 1", len(sent))
			}
			if sent[0].Media.Kind != tc.kind {
				t.Fatalf("sent kind = %q, want %q", sent[0].Media.Kind, tc.kind)
			}
			if len(sent[0].Data) == 0 {
				t.Fatal("no bytes downloaded from telegram")
			}
			if sent[0].Media.Caption != "hi" {
				t.Fatalf("caption = %q, want hi", sent[0].Media.Caption)
			}
		})
	}
}
