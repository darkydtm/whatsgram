package coordinator

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/darkydtm/whatsgram/internal/domain"
	"github.com/darkydtm/whatsgram/internal/media"
)

// A failed conversion falls back to the source bytes, which is the right call, but
// the reason has to survive. Every failure used to be reported as "exit error" and
// logged nowhere, so an uninstalled ffmpeg and a corrupt recording looked identical
// from the outside.
func TestConversionFailureIsReportedWithItsCause(t *testing.T) {
	coord, _, _, _, _ := setupTestEnvironment(t)
	var buf bytes.Buffer
	coord.options.Logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	coord.options.Transcoder = &fakeTranscoder{failWith: &media.ConversionError{
		Reason:    "No space left on device",
		Err:       media.ErrConversionFailed,
		Transient: true,
	}}

	ref := domain.MediaRef{Kind: domain.MediaVoice, MimeType: "audio/ogg"}
	body, out, ok := coord.transcodeForWhatsApp(t.Context(), ref, []byte("ogg"))
	if ok {
		t.Fatal("conversion reported success")
	}
	if string(body) != "ogg" {
		t.Fatalf("source bytes not preserved: %q", body)
	}
	if out.Kind != domain.MediaVoice {
		t.Fatalf("media ref lost: %+v", out)
	}

	// The voice path down to Telegram goes through its own fallback: WhatsApp PTT
	// framing is not what Telegram accepts, so a failure there keeps the source
	// container and used to say nothing about it.
	delivery := domain.Delivery{
		OperationKey: "wa:1:voice",
		Platform:     domain.Telegram,
		Media:        &domain.MediaRef{Kind: domain.MediaVoice, MimeType: "audio/ogg"},
		RawPayload:   []byte("envelope"),
	}
	topic := domain.TopicRef{ChatID: coord.cfg.Telegram.ChatID, ThreadID: 91, Generation: 1}
	if _, err, handled := coord.sendTelegramMedia(t.Context(), delivery, topic, &domain.TextContent{}); !handled {
		t.Fatalf("voice delivery was not handled: %v", err)
	}

	logged := buf.String()
	if !strings.Contains(logged, "No space left on device") {
		t.Fatalf("the conversion cause never reached the log: %q", logged)
	}
	if !strings.Contains(logged, "transient=true") {
		t.Fatalf("the retry hint never reached the log: %q", logged)
	}
}
