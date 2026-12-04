package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
)

func TestPrivatePersistenceRetainsPayloadAcrossReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "private.db")
	s, err := Open(ctx, path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	chat := activeChat(t, s)
	e := event("private-payload")
	e.Raw = []byte("synthetic raw")
	e.Metadata = []byte("synthetic metadata")
	e.Text = &domain.TextContent{Text: "🙂 private text", Entities: []domain.TextEntity{{Kind: "bold", StartUTF16: 0, LengthUTF16: 2, URL: "https://example.invalid", Mention: "user"}}, ReplyTo: e.Target, ForwardLabel: "synthetic forward", MentionTargets: []domain.IdentityLink{{TelegramUserID: 42, WhatsAppJID: "321@s.whatsapp.net"}}}
	if _, err := s.Accept(ctx, e); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(time.Second)
	leased, token, err := s.ClaimInbox(ctx, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	original := leased
	original.InboxID = 0
	if !reflect.DeepEqual(original, e) {
		t.Fatal("private event did not round-trip")
	}
	d := intent(chat, "private-intent")
	d.Text = e.Text
	d.ExpectedVersion = e.Version
	if err := s.PlanEvent(ctx, leased, token, []domain.Delivery{d}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimDelivery(ctx, now, time.Minute)
	if err != nil || !reflect.DeepEqual(claimed.Text, e.Text) {
		t.Fatal("private delivery did not round-trip", err)
	}
	var payload []byte
	if err := s.db.QueryRowContext(ctx, "SELECT state_payload FROM bridge_message WHERE id=?", claimed.MessageID).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var text domain.TextContent
	if err := json.Unmarshal(payload, &text); err != nil || !reflect.DeepEqual(&text, e.Text) {
		t.Fatal("effective text lost persisted data", err)
	}
}

func TestEventGroupRoundTrip(t *testing.T) {
	e := event("grouped")
	index := int32(7)
	e.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
	e.Group = &domain.MessageGroup{ID: "album", Index: &index}
	payload, err := marshalEvent(e)
	if err != nil {
		t.Fatal(err)
	}
	var got domain.Event
	if err := json.Unmarshal(payload, &got); err != nil || !reflect.DeepEqual(got.Group, e.Group) {
		t.Fatalf("group round trip = %#v, %v", got.Group, err)
	}
}

func TestLegacyGroupedReplayKeepsOriginalAdmission(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	e := event("legacy")
	e.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
	admission, err := s.Accept(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	var digest string
	if err := s.db.QueryRowContext(ctx, "SELECT digest FROM bridge_inbox WHERE id=?", admission.InboxID).Scan(&digest); err != nil {
		t.Fatal(err)
	}
	e.Group = &domain.MessageGroup{ID: "album"}
	replay, err := s.Accept(ctx, e)
	if err != nil || replay.Inserted || replay.InboxID != admission.InboxID {
		t.Fatalf("legacy replay = %#v, %v", replay, err)
	}
	var after string
	var members int
	if err := s.db.QueryRowContext(ctx, "SELECT digest FROM bridge_inbox WHERE id=?", admission.InboxID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM bridge_album_member WHERE inbox_id=?", admission.InboxID).Scan(&members); err != nil {
		t.Fatal(err)
	}
	if after != digest || members != 1 {
		t.Fatal("legacy admission or replay membership is incorrect")
	}
}

func TestLegacyReplayJoinsAlbumBeforeClaim(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	legacy := event("102")
	legacy.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
	old, err := s.Accept(ctx, legacy)
	if err != nil {
		t.Fatal(err)
	}
	first := event("101")
	first.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
	first.Group = &domain.MessageGroup{ID: "album"}
	if _, err := s.Accept(ctx, first); err != nil {
		t.Fatal(err)
	}
	legacy.Group = &domain.MessageGroup{ID: "album"}
	if replay, err := s.Accept(ctx, legacy); err != nil || replay.InboxID != old.InboxID || replay.Inserted {
		t.Fatalf("legacy replay = %#v, %v", replay, err)
	}
	if _, err := s.Accept(ctx, legacy); err != nil {
		t.Fatalf("repeated replay: %v", err)
	}
	got, token, err := s.ClaimInbox(ctx, time.Now().Add(2*time.Second), time.Minute)
	if err != nil || got.Key != "101" {
		t.Fatalf("first claim = %q, %v", got.Key, err)
	}
	if err := s.CompleteInbox(ctx, got.InboxID, token, time.Now()); err != nil {
		t.Fatal(err)
	}
	got, _, err = s.ClaimInbox(ctx, time.Now().Add(2*time.Second), time.Minute)
	if err != nil || got.Key != "102" || got.Group != nil {
		t.Fatalf("legacy claim = %q, group=%#v, %v", got.Key, got.Group, err)
	}
}

func TestLegacyReplayEnrolsPendingDelivery(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	chat := activeChat(t, s)
	now := time.Now().Add(2 * time.Second)
	legacy := event("102")
	legacy.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
	e, token := leaseEvent(t, s, legacy, now)
	if err := s.PlanEvent(ctx, e, token, []domain.Delivery{probeIntent(chat, e, e.Key)}, now); err != nil {
		t.Fatal(err)
	}
	first := event("101")
	first.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
	first.Group = &domain.MessageGroup{ID: "album"}
	if _, err := s.Accept(ctx, first); err != nil {
		t.Fatal(err)
	}
	legacy.Group = &domain.MessageGroup{ID: "album"}
	if _, err := s.Accept(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimDelivery(ctx, now, time.Minute); err == nil {
		t.Fatal("legacy delivery bypassed unplanned first member")
	}
	first, token, err := s.ClaimInbox(ctx, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PlanEvent(ctx, first, token, []domain.Delivery{probeIntent(chat, first, first.Key)}, now); err != nil {
		t.Fatal(err)
	}
	d, err := s.ClaimDelivery(ctx, now, time.Minute)
	if err != nil || d.OperationKey != "101" {
		t.Fatalf("first delivery = %q, %v", d.OperationKey, err)
	}
}

func TestLegacyReplayDoesNotEnrollInFlightEvent(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	chat := activeChat(t, s)
	now := time.Now().Add(2 * time.Second)
	legacy := event("102")
	legacy.Media = &domain.MediaRef{Kind: domain.MediaPhoto}
	e, token := leaseEvent(t, s, legacy, now)
	if err := s.PlanEvent(ctx, e, token, []domain.Delivery{probeIntent(chat, e, e.Key)}, now); err != nil {
		t.Fatal(err)
	}
	d, err := s.ClaimDelivery(ctx, now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	legacy.Group = &domain.MessageGroup{ID: "album"}
	if _, err := s.Accept(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM bridge_album_member WHERE inbox_id=?", e.InboxID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("in-flight membership = %d, %v", count, err)
	}
	if d.OperationKey != "102" {
		t.Fatalf("unexpected delivery = %q", d.OperationKey)
	}
}
