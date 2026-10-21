package coordinator

import (
	"context"
	"testing"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
)

// When a WhatsApp chat cannot be routed yet, the event must not be completed: the
// user sent data that would otherwise vanish with no trace. It is deferred instead,
// so the same row comes back once the chat is reachable.
func TestUnroutableWhatsAppEventSurvivesAndComesBack(t *testing.T) {
	coord, st, tgPort, _, _ := setupTestEnvironment(t)
	ctx := context.Background()

	waJID := "15557770001@s.whatsapp.net"
	if err := st.DiscoverChat(ctx, domain.ChatCandidate{WhatsAppJID: waJID, Title: "unroutable", Source: "test"}, -10012345); err != nil {
		t.Fatalf("discover: %v", err)
	}
	// Topic creation fails, so the chat cannot be given a topic on this attempt and
	// the event cannot be routed yet.
	tgPort.mu.Lock()
	tgPort.createTopicErr = domain.AdapterError{Class: domain.Transient, Code: "saturated"}
	tgPort.mu.Unlock()

	event := makeWhatsAppMessageEvent("wa-unroutable", waJID, waJID, false, "must survive")
	if _, err := st.Accept(ctx, event); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := coord.StepInbox(ctx); err != nil {
		t.Fatalf("step inbox: %v", err)
	}

	// Nothing is planned yet, because the event is waiting for the retry delay.
	// What matters is that it is still there: the row comes back instead of being
	// completed with nothing behind it.
	if _, _, err := st.ClaimInbox(ctx, time.Now().Add(time.Hour), time.Minute); err != nil {
		t.Fatalf("the event was completed and lost instead of deferred: %v", err)
	}
}

// Once the chat can be routed, the deferred event produces the delivery it was
// always meant to produce.
func TestDeferredWhatsAppEventDeliversAfterRetry(t *testing.T) {
	coord, st, tgPort, _, _ := setupTestEnvironment(t)
	ctx := context.Background()

	waJID := "15557770002@s.whatsapp.net"
	if err := st.DiscoverChat(ctx, domain.ChatCandidate{WhatsAppJID: waJID, Title: "unroutable", Source: "test"}, -10012345); err != nil {
		t.Fatalf("discover: %v", err)
	}
	tgPort.mu.Lock()
	tgPort.createTopicErr = domain.AdapterError{Class: domain.Transient, Code: "saturated"}
	tgPort.mu.Unlock()

	if _, err := st.Accept(ctx, makeWhatsAppMessageEvent("wa-deferred", waJID, waJID, false, "deliver me")); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := coord.StepInbox(ctx); err != nil {
		t.Fatalf("first step: %v", err)
	}

	// Clear the failure: the retry now succeeds and the message reaches the outbox.
	tgPort.mu.Lock()
	tgPort.createTopicErr = nil
	tgPort.mu.Unlock()

	// Reclaim the deferred row as the runner would once its delay elapses. The delay
	// is the configured retry base, which the fixture leaves at its default.
	time.Sleep(coord.cfg.Runtime.RetryBase + 100*time.Millisecond)
	if err := coord.StepInbox(ctx); err != nil {
		t.Fatalf("second step: %v", err)
	}
	delivery, err := st.ClaimDelivery(ctx, time.Now().Add(time.Minute), time.Minute)
	if err != nil {
		t.Fatalf("the retried event produced no delivery: %v", err)
	}
	if delivery.Platform != domain.Telegram || delivery.Kind != "message.create" {
		t.Fatalf("unexpected delivery: platform=%s kind=%s", delivery.Platform, delivery.Kind)
	}
}
