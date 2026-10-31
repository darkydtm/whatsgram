package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
)

func TestUncertainDeliveryCanBeConfirmedOrRetried(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	chat := activeChat(t, s)
	now := time.Now().Add(time.Second)

	e := event("uncertain")
	e, token := leaseEvent(t, s, e, now)
	if err := s.PlanEvent(ctx, e, token, []domain.Delivery{probeIntent(chat, e, "op-uncertain")}, now); err != nil {
		t.Fatalf("plan: %v", err)
	}
	d, err := s.ClaimDelivery(ctx, now, time.Minute)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if err := s.BeginSend(ctx, d.ID, d.LeaseToken, now); err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := s.FailDelivery(ctx, d.ID, d.LeaseToken, domain.RecoveryDecision{State: "uncertain", ErrorClass: domain.Uncertain}, now); err != nil {
		t.Fatalf("fail: %v", err)
	}

	found, err := s.DeliveryByOperation(ctx, "op-uncertain")
	if err != nil {
		t.Fatalf("lookup by operation: %v", err)
	}
	if found.State != "uncertain" {
		t.Fatalf("state = %q, want uncertain", found.State)
	}

	if err := s.RetryDelivery(ctx, found.Delivery.ID, now); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if again, err := s.Delivery(ctx, found.Delivery.ID); err != nil || again.State != "pending" {
		t.Fatalf("state after retry = %q (%v), want pending", again.State, err)
	}

	dead, err := s.ClaimDelivery(ctx, now.Add(time.Second), time.Minute)
	if err != nil {
		t.Fatalf("reclaim after retry: %v", err)
	}
	if err := s.FailDelivery(ctx, dead.ID, dead.LeaseToken, domain.RecoveryDecision{State: "dead", ErrorClass: domain.Permanent}, now); err != nil {
		t.Fatalf("fail dead: %v", err)
	}
	if err := s.RetryDelivery(ctx, found.Delivery.ID, now); !errors.Is(err, ErrConflict) {
		t.Fatalf("retrying a dead delivery must conflict, got %v", err)
	}
}

func TestConfirmDeliveryRecordsThePart(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	chat := activeChat(t, s)
	now := time.Now().Add(time.Second)

	e := event("confirm")
	e, token := leaseEvent(t, s, e, now)
	if err := s.PlanEvent(ctx, e, token, []domain.Delivery{probeIntent(chat, e, "op-confirm")}, now); err != nil {
		t.Fatalf("plan: %v", err)
	}
	d, err := s.ClaimDelivery(ctx, now, time.Minute)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if err := s.BeginSend(ctx, d.ID, d.LeaseToken, now); err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := s.FailDelivery(ctx, d.ID, d.LeaseToken, domain.RecoveryDecision{State: "uncertain", ErrorClass: domain.Uncertain}, now); err != nil {
		t.Fatalf("fail: %v", err)
	}

	part := domain.DeliveredPart{
		Ref:         domain.MessageRef{Platform: d.Platform, Chat: chat.WhatsAppJID, Author: "me@s.whatsapp.net", ID: "native-77"},
		Role:        domain.RolePrimary,
		BridgeOwned: true,
	}
	if err := s.ConfirmDelivery(ctx, d.ID, []domain.DeliveredPart{part}, now); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	state, err := s.Delivery(ctx, d.ID)
	if err != nil || state.State != "succeeded" {
		t.Fatalf("state = %q (%v), want succeeded", state.State, err)
	}
	parts, err := s.FindParts(ctx, part.Ref)
	if err != nil {
		t.Fatalf("find parts: %v", err)
	}

	var confirmed int
	for _, p := range parts {
		if p.Ref.Platform == part.Ref.Platform && p.Ref.ID == part.Ref.ID && p.BridgeOwned {
			confirmed++
		}
	}
	if confirmed != 1 {
		t.Fatalf("confirmed parts = %d (%d returned), want 1", confirmed, len(parts))
	}
}

func TestRebindSupersedesRowsOfTheOldGeneration(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	chat := activeChat(t, s)
	now := time.Now().Add(time.Second)

	e := event("supersede")
	e, token := leaseEvent(t, s, e, now)
	if err := s.PlanEvent(ctx, e, token, []domain.Delivery{probeIntent(chat, e, "op-old-generation")}, now); err != nil {
		t.Fatalf("plan: %v", err)
	}

	if err := s.SetChatState(ctx, chat.ID, chat.Generation, ChatMissing); err != nil {
		t.Fatalf("mark missing: %v", err)
	}
	if err := s.BindTopic(ctx, chat.WhatsAppJID, domain.TopicRef{ChatID: chat.TelegramChatID, ThreadID: 999, Generation: chat.Generation + 1}); err != nil {
		t.Fatalf("rebind: %v", err)
	}

	state, err := s.DeliveryByOperation(ctx, "op-old-generation")
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if state.State != "superseded" {
		t.Fatalf("state = %q, want superseded", state.State)
	}
}
