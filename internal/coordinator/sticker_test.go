package coordinator

import (
	"context"
	"testing"

	"github.com/darkydtm/whatsgram/internal/domain"
)

// Telegram rejects a caption on a sticker. Attaching one makes the send fail and
// the delivery retry that failure forever, so the sticker must go out bare and its
// text must still reach the user as a follow-up.
func TestStickerIsSentWithoutCaptionAndTextFollows(t *testing.T) {
	coord, _, tgPort, _, _ := setupTestEnvironment(t)
	ctx := context.Background()

	topic := domain.TopicRef{ChatID: coord.cfg.Telegram.ChatID, ThreadID: 12, Generation: 1}
	content := &domain.TextContent{Text: "look at this"}
	delivery := domain.Delivery{
		OperationKey: "wa:1:sticker",
		Platform:     domain.Telegram,
		Kind:         "message.create",
		Media:        &domain.MediaRef{Kind: domain.MediaSticker, MimeType: "image/webp"},
		RawPayload:   []byte("envelope"),
	}

	res, err, handled := coord.sendTelegramMedia(ctx, delivery, topic, content)
	if !handled || err != nil {
		t.Fatalf("sticker not handled: handled=%v err=%v", handled, err)
	}

	tgPort.mu.Lock()
	sent := append([]domain.SendMediaRequest(nil), tgPort.sentMedia...)
	tgPort.mu.Unlock()
	if len(sent) != 1 {
		t.Fatalf("media sends = %d, want 1", len(sent))
	}
	if sent[0].Media.Kind != domain.MediaSticker {
		t.Fatalf("kind = %q, want sticker", sent[0].Media.Kind)
	}
	if sent[0].Media.Caption != "" {
		t.Fatalf("sticker sent with caption %q; Telegram rejects that", sent[0].Media.Caption)
	}
	if len(res.Parts) < 2 {
		t.Fatalf("sticker text must still be delivered, got %d part(s)", len(res.Parts))
	}
	var text string
	for _, req := range tgPort.sentRequests {
		text += req.Content.Text
	}
	if text != "look at this" {
		t.Fatalf("delivered text = %q, want the sticker caption", text)
	}
}
