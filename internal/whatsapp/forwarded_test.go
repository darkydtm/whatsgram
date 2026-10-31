package whatsapp

import (
	"context"
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func TestNormalizeForwardedMessages(t *testing.T) {
	c, err := New(context.Background(), deviceFixture(t, true), Options{})
	if err != nil {
		t.Fatal(err)
	}
	actor := types.NewJID("15550000003", types.DefaultUserServer)
	forwarded := &waE2E.ContextInfo{IsForwarded: proto.Bool(true)}
	cases := []struct {
		name string
		raw  *waE2E.Message
		want string
	}{
		{"text", &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("hello"), ContextInfo: forwarded}}, "Forwarded"},
		{"image", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{ContextInfo: forwarded}}, "Forwarded"},
		{"video", &waE2E.Message{VideoMessage: &waE2E.VideoMessage{ContextInfo: forwarded}}, "Forwarded"},
		{"audio", &waE2E.Message{AudioMessage: &waE2E.AudioMessage{ContextInfo: forwarded}}, "Forwarded"},
		{"document", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{ContextInfo: forwarded}}, "Forwarded"},
		{"sticker", &waE2E.Message{StickerMessage: &waE2E.StickerMessage{ContextInfo: forwarded}}, "Forwarded"},
		{"ordinary", &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("hello"), ContextInfo: &waE2E.ContextInfo{}}}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			events, err := c.NormalizeEvent(context.Background(), messageFixture("FORWARDED-"+tc.name, actor, tc.raw))
			if err != nil || len(events) != 1 {
				t.Fatalf("normalize: %v", err)
			}
			if events[0].Text == nil || events[0].Text.ForwardLabel != tc.want {
				t.Fatalf("text = %#v, want forward label %q", events[0].Text, tc.want)
			}
		})
	}
}
