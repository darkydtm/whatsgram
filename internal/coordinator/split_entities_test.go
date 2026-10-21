package coordinator

import (
	"context"
	"strings"
	"testing"

	"github.com/darkydtm/whatsgram/internal/domain"
	"github.com/darkydtm/whatsgram/internal/media"
)

// Entities are offsets into the whole text. Sending the full list with the first
// chunk made Telegram reject spans that lie past that chunk's end, which failed the
// delivery even though the split itself was correct.
func TestSplitTextPartsKeepEntitiesInsideTheirChunk(t *testing.T) {
	coord, _, tgPort, _, _ := setupTestEnvironment(t)
	ctx := context.Background()

	long := strings.Repeat("b", 9000)
	content := &domain.TextContent{
		Text: long,
		Entities: []domain.TextEntity{
			{Kind: "bold", StartUTF16: 10, LengthUTF16: 5},
			{Kind: "italic", StartUTF16: 8000, LengthUTF16: 5},
		},
	}
	delivery := domain.Delivery{
		OperationKey: "wa:1:split-entities",
		Platform:     domain.Telegram,
		Kind:         "message.create",
		Text:         content,
	}

	res, err := coord.sendTelegram(ctx, delivery)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if len(res.Parts) < 3 {
		t.Fatalf("parts = %d, want the text split into at least 3", len(res.Parts))
	}

	tgPort.mu.Lock()
	texts := append([]domain.SendTextRequest(nil), tgPort.sentRequests...)
	tgPort.mu.Unlock()
	if len(texts) == 0 {
		t.Fatal("nothing was sent")
	}
	for _, sent := range texts {
		length := media.UTF16Length(sent.Content.Text)
		for _, e := range sent.Content.Entities {
			if e.StartUTF16+e.LengthUTF16 > length {
				t.Fatalf("entity %+v falls outside a %d-unit chunk", e, length)
			}
		}
	}
}
