package coordinator

import (
	"context"
	"testing"

	"github.com/darkydtm/whatsgram/internal/domain"
)

func TestPolicyRejectTellsTheSender(t *testing.T) {
	coord, st, tgPort, waPort, _ := setupTestEnvironment(t)
	ctx := context.Background()

	event := makeTelegramMessageEvent("30", coord.cfg.Telegram.ChatID, 999, 7, "hello")
	if _, err := st.Accept(ctx, event); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := coord.StepInbox(ctx); err != nil {
		t.Fatalf("step: %v", err)
	}

	waPort.mu.Lock()
	sentToWhatsApp := len(waPort.sentRequests)
	waPort.mu.Unlock()
	if sentToWhatsApp != 0 {
		t.Fatal("an unauthorized actor reached whatsapp")
	}

	tgPort.mu.Lock()
	requests := append([]domain.SendTextRequest(nil), tgPort.sentRequests...)
	tgPort.mu.Unlock()
	if len(requests) == 0 {
		t.Fatal("the sender was never told the message was refused")
	}
	if requests[0].TelegramTopic.ThreadID != 7 {
		t.Fatalf("notice went to thread %d, want the message's own thread 7", requests[0].TelegramTopic.ThreadID)
	}
}

func TestUnroutableNoticeReachesGeneralTopic(t *testing.T) {
	coord, st, tgPort, _, _ := setupTestEnvironment(t)
	ctx := context.Background()

	event := makeTelegramMessageEvent("31", coord.cfg.Telegram.ChatID, 42, 0, "where does this go")
	if _, err := st.Accept(ctx, event); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := coord.StepInbox(ctx); err != nil {
		t.Fatalf("step: %v", err)
	}

	tgPort.mu.Lock()
	requests := append([]domain.SendTextRequest(nil), tgPort.sentRequests...)
	tgPort.mu.Unlock()
	if len(requests) == 0 {
		t.Fatal("no notice was sent for an unbound General-topic message")
	}
	if requests[0].TelegramTopic.ThreadID != 0 {
		t.Fatalf("notice went to thread %d, want the forum root 0", requests[0].TelegramTopic.ThreadID)
	}
	if requests[0].TelegramTopic.ChatID != coord.cfg.Telegram.ChatID {
		t.Fatalf("notice went to chat %d", requests[0].TelegramTopic.ChatID)
	}
}
