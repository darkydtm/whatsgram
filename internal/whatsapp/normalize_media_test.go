package whatsapp

import (
	"context"
	"testing"

	"github.com/darkydtm/whatsgram/internal/domain"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// Every media body WhatsApp can deliver must normalize into a claimable event
// that carries a MediaRef, otherwise the bridge silently flattens it to a text
// placeholder and the media never reaches Telegram.
func TestNormalizeAllMediaBodies(t *testing.T) {
	c, err := New(context.Background(), deviceFixture(t, true), Options{})
	if err != nil {
		t.Fatal(err)
	}
	actor := types.NewJID("15550000003", types.DefaultUserServer)
	cases := []struct {
		name     string
		raw      *waE2E.Message
		kind     domain.MediaKind
		mime     string
		fileName string
		caption  string
	}{
		{
			name:    "image",
			raw:     &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("pic"), Mimetype: proto.String("image/jpeg"), Width: proto.Uint32(1280), Height: proto.Uint32(960), FileLength: proto.Uint64(4096)}},
			kind:    domain.MediaPhoto,
			mime:    "image/jpeg",
			caption: "pic",
		},
		{
			name:    "video",
			raw:     &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Caption: proto.String("clip"), Mimetype: proto.String("video/mp4"), Seconds: proto.Uint32(12), Width: proto.Uint32(640), Height: proto.Uint32(480), FileLength: proto.Uint64(90000)}},
			kind:    domain.MediaVideo,
			mime:    "video/mp4",
			caption: "clip",
		},
		{
			name: "gif",
			raw: &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
				Mimetype: proto.String("video/mp4"), GifPlayback: proto.Bool(true), FileLength: proto.Uint64(8000),
			}},
			kind: domain.MediaAnimation,
			mime: "video/mp4",
		},
		{
			name: "audio",
			raw:  &waE2E.Message{AudioMessage: &waE2E.AudioMessage{Mimetype: proto.String("audio/mpeg"), Seconds: proto.Uint32(30), FileLength: proto.Uint64(5000)}},
			kind: domain.MediaAudio,
			mime: "audio/mpeg",
		},
		{
			name: "voice",
			raw:  &waE2E.Message{AudioMessage: &waE2E.AudioMessage{Mimetype: proto.String("audio/ogg; codecs=opus"), PTT: proto.Bool(true), Seconds: proto.Uint32(7), FileLength: proto.Uint64(2000)}},
			kind: domain.MediaVoice,
			mime: "audio/ogg; codecs=opus",
		},
		{
			name: "document",
			raw: &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{
				Caption: proto.String("report"), Mimetype: proto.String("application/pdf"), FileName: proto.String("q3.pdf"), FileLength: proto.Uint64(30000),
			}},
			kind:     domain.MediaDocument,
			mime:     "application/pdf",
			fileName: "q3.pdf",
			caption:  "report",
		},
		{
			name: "sticker",
			raw:  &waE2E.Message{StickerMessage: &waE2E.StickerMessage{Mimetype: proto.String("image/webp"), Width: proto.Uint32(512), Height: proto.Uint32(512), FileLength: proto.Uint64(1200)}},
			kind: domain.MediaSticker,
			mime: "image/webp",
		},
		{
			name: "animated-sticker",
			raw:  &waE2E.Message{StickerMessage: &waE2E.StickerMessage{Mimetype: proto.String("image/webp"), IsAnimated: proto.Bool(true), FileLength: proto.Uint64(4000)}},
			kind: domain.MediaAnimation,
			mime: "image/webp",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := c.NormalizeEvent(context.Background(), messageFixture("EVENT-"+tc.name, actor, tc.raw))
			if err != nil || len(got) != 1 {
				t.Fatalf("normalize: %v", err)
			}
			e := got[0]
			if e.Kind != domain.MessageCreate {
				t.Fatalf("kind %q, want message.create", e.Kind)
			}
			if e.Media == nil {
				t.Fatal("media reference lost: telegram can only ever send a text placeholder")
			}
			if e.Media.Kind != tc.kind {
				t.Fatalf("media kind %q, want %q", e.Media.Kind, tc.kind)
			}
			if e.Media.MimeType != tc.mime {
				t.Fatalf("mime %q, want %q", e.Media.MimeType, tc.mime)
			}
			if e.Media.FileName != tc.fileName {
				t.Fatalf("file name %q, want %q", e.Media.FileName, tc.fileName)
			}
			if e.Media.Caption != tc.caption {
				t.Fatalf("caption %q, want %q", e.Media.Caption, tc.caption)
			}
			if e.Validate() != nil {
				t.Fatalf("event with media does not validate: %v", e.Validate())
			}
		})
	}
}

func TestNormalizeMediaKeepsCaptionText(t *testing.T) {
	c, err := New(context.Background(), deviceFixture(t, true), Options{})
	if err != nil {
		t.Fatal(err)
	}
	actor := types.NewJID("15550000003", types.DefaultUserServer)
	raw := &waE2E.Message{VideoMessage: &waE2E.VideoMessage{
		Caption: proto.String("watch this"), Mimetype: proto.String("video/mp4"), FileLength: proto.Uint64(1000),
	}}
	got, err := c.NormalizeEvent(context.Background(), messageFixture("EVENT-cap", actor, raw))
	if err != nil || len(got) != 1 {
		t.Fatalf("normalize: %v", err)
	}
	if got[0].Text == nil || got[0].Text.Text != "watch this" {
		t.Fatalf("caption must survive as text, got %#v", got[0].Text)
	}
}
