package whatsapp

import (
	"context"
	"testing"

	"github.com/darkydtm/whatsgram/internal/domain"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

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

func TestNormalizeAlbumAssociation(t *testing.T) {
	c, err := New(context.Background(), deviceFixture(t, true), Options{})
	if err != nil {
		t.Fatal(err)
	}
	actor := types.NewJID("15550000003", types.DefaultUserServer)
	cases := []struct {
		name      string
		key       *waCommon.MessageKey
		kind      waE2E.MessageAssociation_AssociationType
		index     *int32
		wantGroup bool
	}{
		{"valid", &waCommon.MessageKey{ID: proto.String("ALBUM"), RemoteJID: proto.String("120000@g.us"), Participant: proto.String(actor.String())}, waE2E.MessageAssociation_MEDIA_ALBUM, proto.Int32(0), true},
		{"no-index", &waCommon.MessageKey{ID: proto.String("ALBUM"), Participant: proto.String(actor.String())}, waE2E.MessageAssociation_MEDIA_ALBUM, nil, true},
		{"cross-chat", &waCommon.MessageKey{ID: proto.String("ALBUM"), RemoteJID: proto.String("other@g.us"), Participant: proto.String(actor.String())}, waE2E.MessageAssociation_MEDIA_ALBUM, nil, false},
		{"other-author", &waCommon.MessageKey{ID: proto.String("ALBUM"), Participant: proto.String("15550000004@s.whatsapp.net")}, waE2E.MessageAssociation_MEDIA_ALBUM, nil, false},
		{"missing-author", &waCommon.MessageKey{ID: proto.String("ALBUM")}, waE2E.MessageAssociation_MEDIA_ALBUM, nil, false},
		{"missing-id", &waCommon.MessageKey{Participant: proto.String(actor.String())}, waE2E.MessageAssociation_MEDIA_ALBUM, nil, false},
		{"negative-index", &waCommon.MessageKey{ID: proto.String("ALBUM"), Participant: proto.String(actor.String())}, waE2E.MessageAssociation_MEDIA_ALBUM, proto.Int32(-1), false},
		{"other-type", &waCommon.MessageKey{ID: proto.String("ALBUM"), Participant: proto.String(actor.String())}, waE2E.MessageAssociation_BOT_PLUGIN, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}, MessageContextInfo: &waE2E.MessageContextInfo{MessageAssociation: &waE2E.MessageAssociation{AssociationType: &tc.kind, ParentMessageKey: tc.key, MessageIndex: tc.index}}}
			got, err := c.NormalizeEvent(context.Background(), messageFixture("MEMBER", actor, raw))
			if err != nil || len(got) != 1 || got[0].Validate() != nil {
				t.Fatalf("normalize: %v, events: %d", err, len(got))
			}
			if (got[0].Group != nil) != tc.wantGroup {
				t.Fatalf("group presence = %v", got[0].Group != nil)
			}
			if tc.wantGroup && (got[0].Group.ID != "ALBUM" || (got[0].Group.Index == nil) != (tc.index == nil) || (tc.index != nil && *got[0].Group.Index != *tc.index)) {
				t.Fatal("album identity or index lost")
			}
		})
	}
	header := &waE2E.Message{AlbumMessage: &waE2E.AlbumMessage{}}
	got, err := c.NormalizeEvent(context.Background(), messageFixture("HEADER", actor, header))
	if err != nil || len(got) != 0 {
		t.Fatalf("album header: %d events, %v", len(got), err)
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
