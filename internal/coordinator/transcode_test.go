package coordinator

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/darkydtm/whatsgram/internal/domain"
	"github.com/darkydtm/whatsgram/internal/media"
	"github.com/darkydtm/whatsgram/internal/store"
	"github.com/darkydtm/whatsgram/internal/telegram"
)

// fakeTranscoder stands in for the ffmpeg pipeline without running ffmpeg.
type fakeTranscoder struct {
	voiceCalls int
	videoCalls int
	failWith   error
	kind       media.MediaKind
	payload    []byte
}

func (f *fakeTranscoder) result() (*media.MediaFile, error) {
	if f.failWith != nil {
		return nil, f.failWith
	}
	dir, err := os.MkdirTemp("", "transcode")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "out.ogg")
	if err := os.WriteFile(path, f.payload, 0600); err != nil {
		return nil, err
	}
	return &media.MediaFile{
		Path:     path,
		Kind:     f.kind,
		MimeType: "audio/ogg",
		Filename: "out.ogg",
		Size:     int64(len(f.payload)),
		Cleanup: func() error {
			return os.RemoveAll(dir)
		},
	}, nil
}

func (f *fakeTranscoder) ProcessVoiceWAToTG(ctx context.Context, src io.Reader, size int64) (*media.MediaFile, error) {
	f.voiceCalls++
	return f.result()
}

func (f *fakeTranscoder) ProcessVoiceTGToWA(ctx context.Context, src io.Reader, size int64) (*media.MediaFile, error) {
	f.voiceCalls++
	return f.result()
}

func (f *fakeTranscoder) ProcessVideo(ctx context.Context, src io.Reader, size int64, isVideoNote bool) (*media.MediaFile, error) {
	f.videoCalls++
	return f.result()
}

// A Telegram voice note must be converted before it reaches WhatsApp: both sides
// use OGG Opus for push-to-talk, but not the same container framing.
func TestTelegramVoiceIsTranscodedBeforeWhatsApp(t *testing.T) {
	coord, st, _, waPort, _ := setupTestEnvironment(t)
	transcoder := &fakeTranscoder{kind: media.KindVoice, payload: []byte("converted-ptt")}
	coord.options.Transcoder = transcoder
	ctx := context.Background()
	delivery := boundVoiceDelivery(t, coord, st, ctx)

	if _, err := coord.sendWhatsApp(ctx, delivery); err != nil {
		t.Fatalf("send to whatsapp: %v", err)
	}

	if transcoder.voiceCalls != 1 {
		t.Fatalf("transcoder calls = %d, want 1", transcoder.voiceCalls)
	}
	if got := string(waPort.LastSentMedia().Data); got != "converted-ptt" {
		t.Fatalf("whatsapp got %q, want the converted payload", got)
	}
}

// A missing or failing ffmpeg must degrade the message, never drop it: the original
// bytes still carry the audio.
func TestFailedTranscodeStillDeliversOriginal(t *testing.T) {
	coord, st, _, waPort, _ := setupTestEnvironment(t)
	transcoder := &fakeTranscoder{failWith: errors.New("ffmpeg missing")}
	coord.options.Transcoder = transcoder
	ctx := context.Background()
	delivery := boundVoiceDelivery(t, coord, st, ctx)

	if _, err := coord.sendWhatsApp(ctx, delivery); err != nil {
		t.Fatalf("send to whatsapp: %v", err)
	}

	if transcoder.voiceCalls != 1 {
		t.Fatalf("transcoder calls = %d, want 1", transcoder.voiceCalls)
	}
	if got := string(waPort.LastSentMedia().Data); got != "fake-file-bytes" {
		t.Fatalf("whatsapp got %q, want the original telegram bytes", got)
	}
}

// boundVoiceDelivery normalizes a real Bot API voice update, plans it and returns
// the queued delivery ready to hand to sendWhatsApp.
func boundVoiceDelivery(t *testing.T, coord *Coordinator, st *store.Store, ctx context.Context) domain.Delivery {
	t.Helper()
	const jid = "15550001111@s.whatsapp.net"
	if err := st.DiscoverChat(ctx, domain.ChatCandidate{WhatsAppJID: jid, Title: "Alice", Source: "discovery"}, coord.cfg.Telegram.ChatID); err != nil {
		t.Fatalf("discover chat: %v", err)
	}
	chat, err := st.Chat(ctx, jid)
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	if err := st.BindTopic(ctx, jid, domain.TopicRef{ChatID: coord.cfg.Telegram.ChatID, ThreadID: 5, Generation: chat.Generation + 1}); err != nil {
		t.Fatalf("bind topic: %v", err)
	}

	raw := json.RawMessage(`{"update_id":91,"message":{"message_id":9,"message_thread_id":5,"date":100,"from":{"id":42},"chat":{"id":-10012345,"type":"supergroup"},"voice":{"file_id":"voi","file_unique_id":"u","duration":3,"mime_type":"audio/ogg","file_size":512}}}`)
	event, err := telegram.Normalize(coord.cfg.Telegram, raw, "epoch1")
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if event.Media == nil || event.Media.Kind != domain.MediaVoice {
		t.Fatalf("normalized media = %#v, want voice", event.Media)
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
	if delivery.Media == nil || delivery.Media.Kind != domain.MediaVoice {
		t.Fatalf("delivery media = %#v, want voice", delivery.Media)
	}
	return delivery
}
