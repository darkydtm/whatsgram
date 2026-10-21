package coordinator

import (
	"context"
	"strings"
	"testing"

	"github.com/darkydtm/whatsgram/internal/domain"
)

// A terminal failure leaves a row that blocks every later delivery of the same
// message, so the chat went quiet with nothing said: the row was recorded, unusable,
// and visible only to an operator who happened to run /status. Drive the real path -
// accept, step the inbox, step the delivery - and assert the notice arrives.
func TestTerminalFailureIsReportedToTheChat(t *testing.T) {
	coord, st, tgPort, _, _ := setupTestEnvironment(t)
	ctx := context.Background()

	chat := chatForDelivery(t, st)
	event := makeWhatsAppMessageEvent("wa-stuck-notice", chat.WhatsAppJID, "15550009998@s.whatsapp.net", false, "needs a notice")
	if _, err := st.Accept(ctx, event); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := coord.StepInbox(ctx); err != nil {
		t.Fatalf("step inbox: %v", err)
	}

	// The send reaches the platform and then fails ambiguously: the bridge cannot
	// know whether it was applied, so the row becomes uncertain. The prefix keeps the
	// failure on the delivery itself so the notice about it can still be sent.
	tgPort.mu.Lock()
	tgPort.sendErr = domain.AdapterError{Class: domain.Uncertain, Code: "no_parts", MayHaveApplied: true}
	tgPort.failOpPrefix = "wa:"
	tgPort.mu.Unlock()

	before := tgPort.sentTextCount()
	if err := coord.StepDelivery(ctx); err == nil {
		t.Fatal("the delivery was expected to fail")
	}
	if tgPort.sentTextCount() <= before {
		t.Fatal("the chat was never told its delivery is stuck")
	}

	sent := tgPort.LastSentRequest()
	if !strings.Contains(sent.Content.Text, "uncertain") {
		t.Fatalf("the notice does not name the state: %q", sent.Content.Text)
	}
	if !strings.Contains(sent.Content.Text, "/status") {
		t.Fatalf("the notice does not say how to inspect it: %q", sent.Content.Text)
	}
	if chat.Topic != nil && sent.TelegramTopic.ThreadID != chat.Topic.ThreadID {
		t.Fatalf("notice went to topic %d, want %d", sent.TelegramTopic.ThreadID, chat.Topic.ThreadID)
	}
}

// The retryable branch keeps its own path: a saturated platform retries on its own,
// and a notice per attempt would spam the topic. This pins the branch condition,
// since reaching it through the state machine is covered by the store tests.
func TestRetryableFailureStaysSilent(t *testing.T) {
	if !retryable(domain.AdapterError{Class: domain.Transient, Code: "saturated"}) {
		t.Fatal("a transient failure is no longer retryable, so the notice guard is dead")
	}
	if retryable(domain.AdapterError{Class: domain.Uncertain, Code: "no_parts"}) {
		t.Fatal("an uncertain failure is treated as retryable, so its terminal row would stay silent")
	}
}
