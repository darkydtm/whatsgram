package coordinator

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/darkydtm/whatsgram/internal/domain"
	"github.com/darkydtm/whatsgram/internal/store"
	"github.com/darkydtm/whatsgram/internal/telegram"
)

func TestTelegramMediaReplyTarget(t *testing.T) {
	coord, _, tgPort, _, _ := setupTestEnvironment(t)
	ref := &domain.MessageRef{Platform: domain.Telegram, Chat: "-10012345", Author: "42", ID: "123"}
	content := domain.TextContent{Text: "caption", ReplyTo: ref}
	delivery := domain.Delivery{Platform: domain.Telegram, OperationKey: "media-reply", Media: &domain.MediaRef{Kind: domain.MediaPhoto}, RawPayload: []byte(`{}`)}
	if _, err, handled := coord.sendTelegramMedia(context.Background(), delivery, domain.TopicRef{ChatID: -10012345, ThreadID: 5}, &content); err != nil || !handled {
		t.Fatalf("media send: handled=%v error=%v", handled, err)
	}
	if len(tgPort.sentPhotos) != 1 || tgPort.sentPhotos[0].ReplyTo == nil || tgPort.sentPhotos[0].ReplyTo.ID != ref.ID {
		t.Fatalf("media reply lost target: %+v", tgPort.sentPhotos)
	}
}

func TestWhatsAppMediaReplyAndUnavailableFallback(t *testing.T) {
	coord, _, _, waPort, _ := setupTestEnvironment(t)
	ref := &domain.MessageRef{Platform: domain.WhatsApp, Chat: "15550001111@s.whatsapp.net", Author: "15550001111@s.whatsapp.net", ID: "target"}
	delivery := domain.Delivery{
		OperationKey: "media-reply", Platform: domain.WhatsApp, Kind: "message.create",
		EchoActor: ref.Chat, WhatsAppSendID: "reserved-id",
		Media: &domain.MediaRef{Kind: domain.MediaVoice},
		Text:  &domain.TextContent{ReplyTo: ref}, RawPayload: []byte(`{"file_id":"voice"}`),
	}
	if _, err := coord.sendWhatsApp(context.Background(), delivery, false); err != nil {
		t.Fatal(err)
	}
	if len(waPort.sentMedia) != 1 || waPort.sentMedia[0].ReplyTo == nil || waPort.sentMedia[0].ReplyTo.ID != ref.ID || waPort.sentMedia[0].WhatsAppSendID != "reserved-id" {
		t.Fatalf("media reply was not sent with its target and reserved ID: %+v", waPort.sentMedia)
	}
	delivery.Text = &domain.TextContent{Text: "[Reply to an unavailable message]\n"}
	if _, err := coord.sendWhatsApp(context.Background(), delivery, false); err != nil {
		t.Fatal(err)
	}
	if len(waPort.sentMedia) != 2 || waPort.sentMedia[1].Media.Kind != domain.MediaVoice {
		t.Fatalf("ordinary media text changed media kind: %+v", waPort.sentMedia)
	}
	if _, err := coord.sendWhatsApp(context.Background(), delivery, true); err != nil {
		t.Fatal(err)
	}
	if len(waPort.sentMedia) != 3 || waPort.sentMedia[2].Media.Kind != domain.MediaDocument || waPort.sentMedia[2].Media.Caption != delivery.Text.Text || waPort.sentMedia[2].WhatsAppSendID != "reserved-id" {
		t.Fatalf("captionless fallback was not sent as one reserved document: %+v", waPort.sentMedia)
	}
}

func TestUnresolvedReplyLabelInCaptionDoesNotChangeMediaKind(t *testing.T) {
	coord, st, _, waPort, _ := setupTestEnvironment(t)
	ctx := context.Background()
	setupActiveChat(t, coord, st, "15550001111@s.whatsapp.net", -10012345, 5)
	raw := json.RawMessage(`{"update_id":77,"message":{"message_id":9,"message_thread_id":5,"date":100,"from":{"id":42},"chat":{"id":-10012345,"type":"supergroup"},"caption":"[Reply to an unavailable message]\nordinary text","voice":{"file_id":"voice","file_unique_id":"u","duration":3,"mime_type":"audio/ogg","file_size":512}}}`)
	event, err := telegram.Normalize(coord.cfg.Telegram, raw, "epoch")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Accept(ctx, event); err != nil {
		t.Fatal(err)
	}
	if err := coord.StepInbox(ctx); err != nil {
		t.Fatal(err)
	}
	if err := coord.StepDelivery(ctx); err != nil {
		t.Fatal(err)
	}
	if len(waPort.sentMedia) != 1 || waPort.sentMedia[0].Media.Kind != domain.MediaVoice {
		t.Fatalf("ordinary caption changed media kind: %+v", waPort.sentMedia)
	}
}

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

			if _, err := coord.sendWhatsApp(ctx, delivery, false); err != nil {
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
