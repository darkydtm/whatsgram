package coordinator

import (
	"context"
	"testing"

	"github.com/darkydtm/whatsgram/internal/domain"
)

// A document arrives with a mime type and a filename the sender chose. The port used
// to return bare bytes, so the upload was named "file" plus an extension guessed from
// the media kind and every document reached the topic as "file.bin".
func TestDownloadedMediaKeepsItsDeclaredNameAndType(t *testing.T) {
	coord, _, tgPort, waPort, _ := setupTestEnvironment(t)
	ctx := context.Background()

	waPort.mu.Lock()
	waPort.downloadResult = domain.DownloadedMedia{
		Data:     []byte("pdf-bytes"),
		MimeType: "application/pdf",
		FileName: "invoice.pdf",
	}
	waPort.mu.Unlock()

	delivery := domain.Delivery{
		OperationKey: "wa:1:document",
		Platform:     domain.Telegram,
		Kind:         "message.create",
		Media:        &domain.MediaRef{Kind: domain.MediaDocument},
		RawPayload:   []byte("envelope"),
	}
	topic := domain.TopicRef{ChatID: coord.cfg.Telegram.ChatID, ThreadID: 55, Generation: 1}

	if _, err, handled := coord.sendTelegramMedia(ctx, delivery, topic, &domain.TextContent{Text: "invoice"}); !handled || err != nil {
		t.Fatalf("document not handled: handled=%v err=%v", handled, err)
	}

	sent := tgPort.LastSentMedia()
	if sent.Media.FileName != "invoice.pdf" {
		t.Fatalf("filename = %q, want invoice.pdf", sent.Media.FileName)
	}
	if sent.Media.MimeType != "application/pdf" {
		t.Fatalf("mime = %q, want application/pdf", sent.Media.MimeType)
	}
	if string(sent.Data) != "pdf-bytes" {
		t.Fatalf("payload lost: %q", sent.Data)
	}
}
