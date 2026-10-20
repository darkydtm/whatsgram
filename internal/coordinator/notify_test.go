package coordinator

import (
	"context"
	"strings"
	"testing"

	"github.com/darkydtm/whatsgram/internal/admin"
)

// A pairing secret is a credential: publishing it into the shared meta group lets
// any member link their own device to the bridge's WhatsApp account.
func TestPairRepliesPrivately(t *testing.T) {
	coord, _, tgPort, _, _ := setupTestEnvironment(t)
	ctx := context.Background()

	in := admin.Input{ChatID: coord.cfg.Telegram.ChatID, UserID: 42, HasUser: true, ThreadID: 0}
	if err := coord.replyPrivate(ctx, in, "WhatsApp Pairing Code: 12345678"); err != nil {
		t.Fatalf("private reply failed: %v", err)
	}
	req := tgPort.LastSentRequest()
	if req.TelegramTopic.ChatID != 42 {
		t.Fatalf("pairing secret went to chat %d, want the caller's DM 42", req.TelegramTopic.ChatID)
	}
	if req.TelegramTopic.ThreadID != 0 {
		t.Fatalf("a direct message must not carry a thread id, got %d", req.TelegramTopic.ThreadID)
	}
}

// An unroutable message used to be completed in complete silence, so a user typing
// into an unbound topic lost their message with no feedback at all.
func TestUnroutableMessageNotifiesUser(t *testing.T) {
	coord, st, tgPort, _, _ := setupTestEnvironment(t)
	ctx := context.Background()

	ev := makeTelegramMessageEvent("unroutable-1", coord.cfg.Telegram.ChatID, 42, 424242, "hello into the void")
	if _, err := st.Accept(ctx, ev); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := coord.StepInbox(ctx); err != nil {
		t.Fatalf("step inbox: %v", err)
	}
	sent := tgPort.LastSentRequest()
	if sent.TelegramTopic.ThreadID != 424242 {
		t.Fatalf("no notice sent to the offending topic, last send was %#v", sent)
	}
	if !strings.Contains(sent.Content.Text, "not linked") {
		t.Fatalf("notice does not explain the problem: %q", sent.Content.Text)
	}
}
