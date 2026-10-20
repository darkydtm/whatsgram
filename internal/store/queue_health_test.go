package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
)

func cappedStore(t *testing.T, inbox, outbox int) *Store {
	t.Helper()
	s, err := OpenWithOptions(context.Background(), t.TempDir()+"/cap.db", time.Second, Options{
		MaxInboxCount: inbox, MaxInboxBytes: 1 << 20, MaxOutboxCount: outbox, MaxOutboxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func probeIntent(chat Chat, e domain.Event, key string) domain.Delivery {
	return domain.Delivery{
		OperationKey:    key,
		Platform:        domain.WhatsApp,
		Kind:            string(domain.MessageCreate),
		ChatID:          chat.ID,
		TopicGeneration: chat.Generation,
		WhatsAppSendID:  "wa-" + key,
		EchoActor:       "account",
		ExpectedVersion: e.Version,
		Text:            &domain.TextContent{Text: "hello"},
	}
}

// A quarantined row is terminal, so it must never consume the inbox quota in a
// way that stops valid traffic.
func TestQuarantinedRowsDoNotWedgeAdmission(t *testing.T) {
	ctx := context.Background()
	s := cappedStore(t, 3, 100)
	for i := 0; i < 3; i++ {
		e := event("q" + string(rune('0'+i)))
		e.Kind = "telegram.unknown"
		e.Target = nil
		if _, err := s.Accept(ctx, e); err != nil {
			t.Fatalf("accept unknown %d: %v", i, err)
		}
	}
	if _, err := s.Accept(ctx, event("valid")); err != nil {
		t.Fatalf("a valid message must still be admitted after quarantined rows: %v", err)
	}
	var pending, quarantined int
	if err := s.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM bridge_inbox WHERE state='pending'").Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM bridge_inbox WHERE state='quarantined'").Scan(&quarantined); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatalf("expected the one valid event to be pending, got %d", pending)
	}
	if quarantined >= 3 {
		t.Fatalf("expected eviction of quarantined rows, still %d", quarantined)
	}
}

// Real pending pressure must still be refused rather than silently dropped.
func TestPendingPressureStillSaturates(t *testing.T) {
	ctx := context.Background()
	s := cappedStore(t, 2, 100)
	for i := 0; i < 2; i++ {
		if _, err := s.Accept(ctx, event("p"+string(rune('0'+i)))); err != nil {
			t.Fatalf("accept %d: %v", i, err)
		}
	}
	if _, err := s.Accept(ctx, event("third")); !errors.Is(err, ErrSaturated) {
		t.Fatalf("expected saturation, got %v", err)
	}
}

// Terminal outbox states must not consume the global outbox quota.
func TestStuckOutboxRowsDoNotWedgePlanning(t *testing.T) {
	ctx := context.Background()
	s := cappedStore(t, 100, 2)
	chat := activeChat(t, s)
	now := time.Now().Add(time.Second)

	e1, tok1 := leaseEvent(t, s, event("1"), now)
	if err := s.PlanEvent(ctx, e1, tok1, []domain.Delivery{probeIntent(chat, e1, "op-1")}, now); err != nil {
		t.Fatalf("plan 1: %v", err)
	}
	d1, err := s.ClaimDelivery(ctx, now, time.Minute)
	if err != nil {
		t.Fatalf("claim 1: %v", err)
	}
	if err := s.BeginSend(ctx, d1.ID, d1.LeaseToken, now); err != nil {
		t.Fatalf("begin 1: %v", err)
	}
	if err := s.FailDelivery(ctx, d1.ID, d1.LeaseToken, domain.RecoveryDecision{State: "uncertain", ErrorClass: domain.Uncertain}, now); err != nil {
		t.Fatalf("fail 1: %v", err)
	}

	e2, tok2 := leaseEvent(t, s, event("2"), now)
	if err := s.PlanEvent(ctx, e2, tok2, []domain.Delivery{probeIntent(chat, e2, "op-2")}, now); err != nil {
		t.Fatalf("plan 2: %v", err)
	}
	d2, err := s.ClaimDelivery(ctx, now, time.Minute)
	if err != nil {
		t.Fatalf("claim 2: %v", err)
	}
	if err := s.FailDelivery(ctx, d2.ID, d2.LeaseToken, domain.RecoveryDecision{State: "blocked", ErrorClass: domain.Permission}, now); err != nil {
		t.Fatalf("fail 2: %v", err)
	}

	e3, tok3 := leaseEvent(t, s, event("3"), now)
	if err := s.PlanEvent(ctx, e3, tok3, []domain.Delivery{probeIntent(chat, e3, "op-3")}, now); err != nil {
		t.Fatalf("a terminal uncertain+blocked pair must not stop new planning: %v", err)
	}
}

// A blocked chat-level row must not silence every later message of that chat.
func TestBlockedChatLevelRowDoesNotStarveChat(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	chat := activeChat(t, s)
	now := time.Now().Add(time.Second)

	rename := event("rename")
	rename.Kind = domain.ChatTitle
	rename.Target = nil
	rename.Text = &domain.TextContent{Text: "new title"}
	rename.TelegramThreadID = 9
	rename, tok := leaseEvent(t, s, rename, now)
	if err := s.PlanEvent(ctx, rename, tok, []domain.Delivery{{
		OperationKey:    "op-rename",
		Platform:        domain.Telegram,
		Kind:            "topic.rename",
		ChatID:          chat.ID,
		TopicGeneration: chat.Generation,
		ExpectedVersion: rename.Version,
	}}, now); err != nil {
		t.Fatalf("plan rename: %v", err)
	}
	dr, err := s.ClaimDelivery(ctx, now, time.Minute)
	if err != nil {
		t.Fatalf("claim rename: %v", err)
	}
	if err := s.FailDelivery(ctx, dr.ID, dr.LeaseToken, domain.RecoveryDecision{State: "blocked", ErrorClass: domain.Permission}, now); err != nil {
		t.Fatalf("fail rename: %v", err)
	}

	msg := event("msg")
	msg, tok2 := leaseEvent(t, s, msg, now)
	if err := s.PlanEvent(ctx, msg, tok2, []domain.Delivery{probeIntent(chat, msg, "op-msg")}, now); err != nil {
		t.Fatalf("plan msg: %v", err)
	}
	d, err := s.ClaimDelivery(ctx, now.Add(time.Hour), time.Minute)
	if err != nil {
		t.Fatalf("a blocked topic.rename row must not starve the chat: %v", err)
	}
	if d.OperationKey != "op-msg" {
		t.Fatalf("unexpected claim %q", d.OperationKey)
	}
}
