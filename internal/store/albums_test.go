package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
)

func TestAlbumDeliveryWaitsForEarlierMember(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	chat := activeChat(t, s)
	now := time.Now().Add(2 * time.Second)
	for _, n := range []int32{2, 1} {
		e := event(string(rune('0' + n)))
		e.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
		e.Group = &domain.MessageGroup{ID: "album", Index: &n}
		if _, err := s.Accept(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		e, token, err := s.ClaimInbox(ctx, now, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.PlanEvent(ctx, e, token, []domain.Delivery{probeIntent(chat, e, e.Key)}, now); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.ClaimDelivery(ctx, now, time.Minute)
	if err != nil || first.OperationKey != "1" {
		t.Fatalf("first delivery = %q, %v", first.OperationKey, err)
	}
	if _, err := s.ClaimDelivery(ctx, now, time.Minute); !errors.Is(err, ErrNoWork) {
		t.Fatalf("later member must wait: %v", err)
	}
}

func TestAlbumOverflowLateAndUnrelatedDelivery(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	chat := activeChat(t, s)
	now := time.Now().Add(2 * time.Second)
	for n := int32(12); n >= 1; n-- {
		e := event(fmt.Sprintf("member-%02d", n))
		e.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
		e.Group = &domain.MessageGroup{ID: "album", Index: &n}
		if _, err := s.Accept(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE bridge_album SET deadline_ms=0"); err != nil {
		t.Fatal(err)
	}
	lateIndex := int32(0)
	late := event("late")
	late.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
	late.Group = &domain.MessageGroup{ID: "album", Index: &lateIndex}
	if _, err := s.Accept(ctx, late); err != nil {
		t.Fatal(err)
	}
	unrelated := event("unrelated")
	if _, err := s.Accept(ctx, unrelated); err != nil {
		t.Fatal(err)
	}
	for range 14 {
		e, token, err := s.ClaimInbox(ctx, now, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.PlanEvent(ctx, e, token, []domain.Delivery{probeIntent(chat, e, e.Key)}, now); err != nil {
			t.Fatal(err)
		}
	}
	for n := 1; n <= 12; n++ {
		d, err := s.ClaimDelivery(ctx, now, time.Minute)
		if err != nil || d.OperationKey != fmt.Sprintf("member-%02d", n) {
			t.Fatalf("member %d: %q, %v", n, d.OperationKey, err)
		}
		if n == 1 {
			if _, err := s.db.ExecContext(ctx, "UPDATE bridge_outbox SET state='blocked' WHERE id=?", d.ID); err != nil {
				t.Fatal(err)
			}
			other, err := s.ClaimDelivery(ctx, now, time.Minute)
			if err != nil || other.OperationKey != "unrelated" {
				t.Fatalf("unrelated delivery: %q, %v", other.OperationKey, err)
			}
		}
		if _, err := s.db.ExecContext(ctx, "UPDATE bridge_outbox SET state='succeeded' WHERE id=?", d.ID); err != nil {
			t.Fatal(err)
		}
	}
	d, err := s.ClaimDelivery(ctx, now, time.Minute)
	if err != nil || d.OperationKey != "late" {
		t.Fatalf("late delivery: %q, %v", d.OperationKey, err)
	}
}

func TestAlbumDeadlineAndRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "album.db")
	s, err := Open(ctx, path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	chat := activeChat(t, s)
	e := event("member")
	e.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
	e.Group = &domain.MessageGroup{ID: "album"}
	if _, err := s.Accept(ctx, e); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := s.db.ExecContext(ctx, "UPDATE bridge_album SET deadline_ms=?", now.Add(time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ClaimInbox(ctx, now, time.Minute); !errors.Is(err, ErrNoWork) {
		t.Fatalf("inbox before deadline: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now = now.Add(2 * time.Minute)
	e, token, err := s.ClaimInbox(ctx, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PlanEvent(ctx, e, token, []domain.Delivery{probeIntent(chat, e, e.Key)}, now); err != nil {
		t.Fatal(err)
	}
	d, err := s.ClaimDelivery(ctx, now, time.Minute)
	if err != nil || d.OperationKey != "member" {
		t.Fatalf("delivery after restart: %q, %v", d.OperationKey, err)
	}
}

func TestAlbumScopeAndUnplannedMember(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	chat := activeChat(t, s)
	now := time.Now().Add(2 * time.Second)
	for _, key := range []string{"first", "second", "other-author"} {
		e := event(key)
		n := int32(1)
		if key == "second" {
			n = 2
		}
		if key == "other-author" {
			e.Actor = "another"
			e.Target.Author = e.Actor
		}
		e.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
		e.Group = &domain.MessageGroup{ID: "shared", Index: &n}
		if _, err := s.Accept(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.ClaimInbox(ctx, now, time.Minute); err != nil {
		t.Fatal(err)
	}
	e, token, err := s.ClaimInbox(ctx, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if e.Key != "other-author" {
		t.Fatalf("independent group inbox = %q", e.Key)
	}
	if err := s.PlanEvent(ctx, e, token, []domain.Delivery{probeIntent(chat, e, e.Key)}, now); err != nil {
		t.Fatal(err)
	}
	d, err := s.ClaimDelivery(ctx, now, time.Minute)
	if err != nil || d.OperationKey != "other-author" {
		t.Fatalf("independent group delivery = %q, %v", d.OperationKey, err)
	}
}

func TestAlbumMembersKeepIndividualMappings(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	chat := activeChat(t, s)
	now := time.Now().Add(2 * time.Second)
	for _, key := range []string{"1", "2"} {
		e := event(key)
		e.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
		e.Group = &domain.MessageGroup{ID: "album"}
		if _, err := s.Accept(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		e, token, err := s.ClaimInbox(ctx, now, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.PlanEvent(ctx, e, token, []domain.Delivery{probeIntent(chat, e, e.Key)}, now); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"1", "2"} {
		d, err := s.ClaimDelivery(ctx, now, time.Minute)
		if err != nil || d.OperationKey != key {
			t.Fatalf("claim %s: %q, %v", key, d.OperationKey, err)
		}
		if err := s.BeginSend(ctx, d.ID, d.LeaseToken, now); err != nil {
			t.Fatal(err)
		}
		part := domain.DeliveredPart{Ref: domain.MessageRef{Platform: domain.WhatsApp, Chat: chat.WhatsAppJID, Author: "account", ID: d.WhatsAppSendID}, Role: domain.RolePrimary, BridgeOwned: true}
		if err := s.CompleteDelivery(ctx, d.ID, d.LeaseToken, domain.Completion{Result: domain.SendResult{Parts: []domain.DeliveredPart{part}}, AppliedVersion: d.ExpectedVersion}, now); err != nil {
			t.Fatal(err)
		}
		parts, err := s.FindParts(ctx, *event(key).Target)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, p := range parts {
			if p.Ref == part.Ref {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing mapping for %s", key)
		}
	}
}

func TestAlbumLeasedMemberRetiredAfterTopicRebind(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	chat := activeChat(t, s)
	now := time.Now().Add(2 * time.Second)
	e := event("first")
	e.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
	e.Group = &domain.MessageGroup{ID: "album"}
	if _, err := s.Accept(ctx, e); err != nil {
		t.Fatal(err)
	}
	e, token, err := s.ClaimInbox(ctx, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PlanEvent(ctx, e, token, []domain.Delivery{probeIntent(chat, e, e.Key)}, now); err != nil {
		t.Fatal(err)
	}
	first, err := s.ClaimDelivery(ctx, now, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetChatState(ctx, chat.ID, chat.Generation, ChatMissing); err != nil {
		t.Fatal(err)
	}
	if err := s.BindTopic(ctx, chat.WhatsAppJID, domain.TopicRef{ChatID: chat.TelegramChatID, ThreadID: 10, Generation: chat.Generation + 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecoverExpiredLeases(ctx, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	state, err := s.Delivery(ctx, first.ID)
	if err != nil || state.State != "superseded" {
		t.Fatalf("old delivery state = %s, %v", state.State, err)
	}
	chat, err = s.Chat(ctx, chat.WhatsAppJID)
	if err != nil {
		t.Fatal(err)
	}
	later := event("later")
	later.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
	later.Group = &domain.MessageGroup{ID: "album"}
	if _, err := s.Accept(ctx, later); err != nil {
		t.Fatal(err)
	}
	later, token, err = s.ClaimInbox(ctx, now.Add(2*time.Second), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PlanEvent(ctx, later, token, []domain.Delivery{probeIntent(chat, later, later.Key)}, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	d, err := s.ClaimDelivery(ctx, now.Add(2*time.Second), time.Minute)
	if err != nil || d.OperationKey != "later" {
		t.Fatalf("later delivery = %q, %v", d.OperationKey, err)
	}
}

func TestMigrationRecoversPersistedGroupWithoutInventingLegacyGroups(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	for _, key := range []string{"2", "1"} {
		e := event(key)
		e.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
		e.Group = &domain.MessageGroup{ID: "album"}
		if _, err := s.Accept(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	legacy := event("legacy")
	legacy.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
	if _, err := s.Accept(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM bridge_album_member; DELETE FROM bridge_album; DELETE FROM bridge_migration WHERE version>=3"); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, s.db, bridgeMigrations()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM bridge_album_member").Scan(&count); err != nil || count != 2 {
		t.Fatalf("restored members = %d, %v", count, err)
	}
	now := time.Now().Add(5 * time.Second)
	e, _, err := s.ClaimInbox(ctx, now, time.Minute)
	if err != nil || e.Key != "1" {
		t.Fatalf("first grouped member = %q, %v", e.Key, err)
	}
	e, _, err = s.ClaimInbox(ctx, now, time.Minute)
	if err != nil || e.Key != "legacy" {
		t.Fatalf("standalone legacy event = %q, %v", e.Key, err)
	}
}

func TestMigrationRecoversLeasedOutboxMembership(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	chat := activeChat(t, s)
	now := time.Now().Add(5 * time.Second)
	for _, key := range []string{"1", "2"} {
		e := event(key)
		e.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
		e.Group = &domain.MessageGroup{ID: "album"}
		if _, err := s.Accept(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		e, token, err := s.ClaimInbox(ctx, now, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.PlanEvent(ctx, e, token, []domain.Delivery{probeIntent(chat, e, e.Key)}, now); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.ClaimDelivery(ctx, now, time.Minute)
	if err != nil || first.OperationKey != "1" {
		t.Fatalf("first delivery = %q, %v", first.OperationKey, err)
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM bridge_album_member; DELETE FROM bridge_album; DELETE FROM bridge_migration WHERE version>=3"); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, s.db, bridgeMigrations()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimDelivery(ctx, now, time.Minute); !errors.Is(err, ErrNoWork) {
		t.Fatalf("later delivery bypassed lease: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE bridge_outbox SET state='succeeded' WHERE id=?", first.ID); err != nil {
		t.Fatal(err)
	}
	second, err := s.ClaimDelivery(ctx, now, time.Minute)
	if err != nil || second.OperationKey != "2" {
		t.Fatalf("second delivery = %q, %v", second.OperationKey, err)
	}
}

func TestMigrationOrdersNineteenDigitTelegramIDs(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	for _, key := range []string{"1000000000000000001", "1000000000000000000", "9223372036854775807", "9223372036854775808"} {
		e := event(key)
		e.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
		e.Group = &domain.MessageGroup{ID: "album"}
		if _, err := s.Accept(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE bridge_album_member SET source_order=NULL; DELETE FROM bridge_migration WHERE version=4"); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, s.db, bridgeMigrations()); err != nil {
		t.Fatal(err)
	}
	var maxOrder int64
	if err := s.db.QueryRowContext(ctx, `SELECT m.source_order FROM bridge_album_member m JOIN bridge_inbox i ON i.id=m.inbox_id WHERE json_extract(i.payload,'$.Target.ID')='9223372036854775807'`).Scan(&maxOrder); err != nil || maxOrder != 9223372036854775807 {
		t.Fatalf("maximum order = %d, %v", maxOrder, err)
	}
	var overflowNull bool
	if err := s.db.QueryRowContext(ctx, `SELECT m.source_order IS NULL FROM bridge_album_member m JOIN bridge_inbox i ON i.id=m.inbox_id WHERE json_extract(i.payload,'$.Target.ID')='9223372036854775808'`).Scan(&overflowNull); err != nil || !overflowNull {
		t.Fatalf("overflow order is null = %t, %v", overflowNull, err)
	}
	e, _, err := s.ClaimInbox(ctx, time.Now().Add(5*time.Second), time.Minute)
	if err != nil || e.Key != "1000000000000000000" {
		t.Fatalf("first member = %q, %v", e.Key, err)
	}
}

func TestStalePendingAlbumDeliveryRetired(t *testing.T) {
	for _, mode := range []string{"recovery", "migration"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s := testStore(t)
			chat := activeChat(t, s)
			now := time.Now().Add(2 * time.Second)
			e := event("first")
			e.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
			e.Group = &domain.MessageGroup{ID: "album"}
			if _, err := s.Accept(ctx, e); err != nil {
				t.Fatal(err)
			}
			e, token, err := s.ClaimInbox(ctx, now, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PlanEvent(ctx, e, token, []domain.Delivery{probeIntent(chat, e, e.Key)}, now); err != nil {
				t.Fatal(err)
			}
			first, err := s.ClaimDelivery(ctx, now, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.SetChatState(ctx, chat.ID, chat.Generation, ChatMissing); err != nil {
				t.Fatal(err)
			}
			if err := s.BindTopic(ctx, chat.WhatsAppJID, domain.TopicRef{ChatID: chat.TelegramChatID, ThreadID: 10, Generation: chat.Generation + 1}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.ExecContext(ctx, "UPDATE bridge_outbox SET state='pending',lease_token=NULL,lease_until_ms=NULL WHERE id=?", first.ID); err != nil {
				t.Fatal(err)
			}
			if mode == "migration" {
				if _, err := s.db.ExecContext(ctx, "DELETE FROM bridge_migration WHERE version=4"); err != nil {
					t.Fatal(err)
				}
				if err := migrate(ctx, s.db, bridgeMigrations()); err != nil {
					t.Fatal(err)
				}
			} else if err := s.RecoverExpiredLeases(ctx, now); err != nil {
				t.Fatal(err)
			}
			state, err := s.Delivery(ctx, first.ID)
			if err != nil || state.State != "superseded" {
				t.Fatalf("stale delivery = %q, %v", state.State, err)
			}
			chat, err = s.Chat(ctx, chat.WhatsAppJID)
			if err != nil {
				t.Fatal(err)
			}
			later := event("later")
			later.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
			later.Group = &domain.MessageGroup{ID: "album"}
			if _, err := s.Accept(ctx, later); err != nil {
				t.Fatal(err)
			}
			later, token, err = s.ClaimInbox(ctx, now, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PlanEvent(ctx, later, token, []domain.Delivery{probeIntent(chat, later, later.Key)}, now); err != nil {
				t.Fatal(err)
			}
			d, err := s.ClaimDelivery(ctx, now, time.Minute)
			if err != nil || d.OperationKey != "later" {
				t.Fatalf("later delivery = %q, %v", d.OperationKey, err)
			}
		})
	}
}

func TestStalePendingStartedDeliveryRemainsUncertain(t *testing.T) {
	for _, mode := range []string{"recovery", "migration"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s := testStore(t)
			chat := activeChat(t, s)
			now := time.Now().Add(time.Second)
			e, token := leaseEvent(t, s, event("started"), now)
			if err := s.PlanEvent(ctx, e, token, []domain.Delivery{probeIntent(chat, e, e.Key)}, now); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.ExecContext(ctx, "UPDATE bridge_outbox SET send_started_at_ms=1; UPDATE bridge_chat SET topic_generation=topic_generation+1"); err != nil {
				t.Fatal(err)
			}
			if mode == "migration" {
				if _, err := s.db.ExecContext(ctx, "DELETE FROM bridge_migration WHERE version=4"); err != nil {
					t.Fatal(err)
				}
				if err := migrate(ctx, s.db, bridgeMigrations()); err != nil {
					t.Fatal(err)
				}
			} else if err := s.RecoverExpiredLeases(ctx, now); err != nil {
				t.Fatal(err)
			}
			d, err := s.DeliveryByOperation(ctx, e.Key)
			if err != nil || d.State != "uncertain" {
				t.Fatalf("started stale delivery = %q, %v", d.State, err)
			}
		})
	}
}
