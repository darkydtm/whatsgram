package coordinator

import (
	"context"
	"strings"
	"testing"

	"github.com/darkydtm/whatsgram/internal/domain"
)

// A caption longer than the Telegram limit must not lose its tail and must not
// carry entity spans that fall outside the truncated part: the adapter rejects
// out-of-range entities as an invalid target, which would kill the whole delivery.
func TestMediaCaptionOverflowIsDeliveredAndEntitiesTrimmed(t *testing.T) {
	coord, _, tgPort, _, _ := setupTestEnvironment(t)
	ctx := context.Background()

	long := strings.Repeat("a", 1200)
	topic := domain.TopicRef{ChatID: coord.cfg.Telegram.ChatID, ThreadID: 77, Generation: 1}
	content := &domain.TextContent{
		Text:     long,
		Entities: []domain.TextEntity{{Kind: "bold", StartUTF16: 1100, LengthUTF16: 10, Mention: ""}},
	}
	delivery := domain.Delivery{
		OperationKey: "wa:1:key",
		Platform:     domain.Telegram,
		Kind:         "message.create",
		Media:        &domain.MediaRef{Kind: domain.MediaPhoto, MimeType: "image/jpeg"},
		RawPayload:   []byte("envelope"),
	}
	res, err, handled := coord.sendTelegramMedia(ctx, delivery, topic, content)
	if !handled || err != nil {
		t.Fatalf("media not handled: handled=%v err=%v", handled, err)
	}

	photo := tgPort.LastSentPhoto()
	if photo.Caption == "" {
		t.Fatal("caption lost")
	}
	for _, e := range photo.Entities {
		if e.StartUTF16+e.LengthUTF16 > len([]rune(photo.Caption)) {
			t.Fatalf("entity [%d,+%d] falls outside the truncated caption of %d runes", e.StartUTF16, e.LengthUTF16, len([]rune(photo.Caption)))
		}
	}
	if len(res.Parts) < 2 {
		t.Fatalf("the caption overflow must be delivered as extra parts, got %d parts", len(res.Parts))
	}
	var deliveredText strings.Builder
	for _, req := range tgPort.sentRequests {
		deliveredText.WriteString(req.Content.Text)
	}
	if !strings.HasSuffix(deliveredText.String(), strings.Repeat("a", 100)) {
		t.Fatal("the tail of the caption was dropped")
	}
}
