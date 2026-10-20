package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
)

// An edit must never overtake its create. applySource refuses to plan an edit whose
// target part does not exist yet, which is the structural guarantee the rewritten
// ClaimDelivery anti-join relies on: that join only ever has to order rows whose
// message already exists.
func TestEditCannotBePlannedBeforeItsCreateLands(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	chat := activeChat(t, s)
	now := time.Now().Add(time.Second)

	edit := event("edit-early")
	edit.Kind = domain.MessageEdit
	edit.Source = domain.WhatsApp
	edit.Chat = chat.WhatsAppJID
	edit.Target = &domain.MessageRef{Platform: domain.WhatsApp, Chat: chat.WhatsAppJID, Author: "me@s.whatsapp.net", ID: "wa-missing"}
	edit.Actor = "me@s.whatsapp.net"
	edit.Raw = []byte("synthetic-edit")
	edit, editToken := leaseEvent(t, s, edit, now)
	earlyDelivery := probeIntent(chat, edit, "op-edit-early")
	earlyDelivery.Kind = string(domain.MessageEdit)

	if err := s.PlanEvent(ctx, edit, editToken, []domain.Delivery{earlyDelivery}, now); !errors.Is(err, ErrNoWork) {
		t.Fatalf("an edit with no existing target must not be planned, got %v", err)
	}
	if _, err := s.ClaimDelivery(ctx, now, time.Minute); err == nil {
		t.Fatal("no delivery may become claimable from an unplannable edit")
	}
}

// Once the create has been delivered, its part exists and an edit for the same
// message is both plannable and claimable - the anti-join rewrite must not have
// closed that path.
func TestEditBecomesClaimableAfterCreateDelivers(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	chat := activeChat(t, s)
	now := time.Now().Add(time.Second)

	create := event("create")
	create, createToken := leaseEvent(t, s, create, now)
	if err := s.PlanEvent(ctx, create, createToken, []domain.Delivery{probeIntent(chat, create, "op-create")}, now); err != nil {
		t.Fatalf("plan create: %v", err)
	}
	first, err := s.ClaimDelivery(ctx, now, time.Minute)
	if err != nil {
		t.Fatalf("claim create: %v", err)
	}
	if err := s.BeginSend(ctx, first.ID, first.LeaseToken, now); err != nil {
		t.Fatalf("begin create: %v", err)
	}
	part := domain.DeliveredPart{
		Ref:         domain.MessageRef{Platform: domain.WhatsApp, Chat: chat.WhatsAppJID, Author: "me@s.whatsapp.net", ID: "wa-1"},
		Role:        domain.RolePrimary,
		BridgeOwned: true,
	}
	if err := s.CompleteDelivery(ctx, first.ID, first.LeaseToken, domain.Completion{Result: domain.SendResult{Parts: []domain.DeliveredPart{part}}, AppliedVersion: create.Version}, now); err != nil {
		t.Fatalf("complete create: %v", err)
	}

	edit := event("edit")
	edit.Kind = domain.MessageEdit
	edit.Source = domain.WhatsApp
	edit.Chat = chat.WhatsAppJID
	edit.Target = &part.Ref
	edit.Actor = "me@s.whatsapp.net"
	edit.Raw = []byte("synthetic-edit")
	// A real edit carries a later revision; an equal or older one is deliberately
	// suppressed as stale by applySource.
	edit.Version.Order = create.Version.Order + 1
	edit.Version.Digest = "digest-edit"
	edit, editToken := leaseEvent(t, s, edit, now)
	editDelivery := probeIntent(chat, edit, "op-edit")
	editDelivery.Kind = string(domain.MessageEdit)
	// The delivery must carry the same version as its event, and an edit delivery
	// requires the part it modifies - insertDelivery rejects a targetless edit.
	editDelivery.ExpectedVersion = edit.Version
	editDelivery.Target = &part.Ref
	if err := s.PlanEvent(ctx, edit, editToken, []domain.Delivery{editDelivery}, now); err != nil {
		t.Fatalf("plan edit after create delivered: %v", err)
	}
	second, err := s.ClaimDelivery(ctx, now.Add(time.Second), time.Minute)
	if err != nil {
		t.Fatalf("edit must be claimable once its create succeeded: %v", err)
	}
	if second.OperationKey != "op-edit" {
		t.Fatalf("claim = %q, want op-edit", second.OperationKey)
	}
}
