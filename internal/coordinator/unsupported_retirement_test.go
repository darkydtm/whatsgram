package coordinator

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
	"github.com/darkydtm/whatsgram/internal/store"
)

// whatsappEnvelope mirrors the adapter's private envelope shape so a test event
// can carry the fields the coordinator reads.
func whatsappEnvelope(id, chat, sender string, fromMe bool, at time.Time) []byte {
	raw, _ := json.Marshal(struct {
		ID        string `json:"id"`
		Chat      string `json:"chat"`
		Sender    string `json:"sender"`
		FromMe    bool   `json:"from_me"`
		Timestamp int64  `json:"timestamp"`
	}{id, chat, sender, fromMe, at.UnixMilli()})
	return raw
}

// TestUnsupportedWhatsAppEventIsRetiredNotRequeued reproduces the permanent
// admission churn seen in production: 19 WhatsApp rows sat in `leased` state with
// their available_at a full day in the past, re-claimed and rejected on every poll.
//
// The coordinator's default branch plans a `message.create` delivery for any
// WhatsApp event it does not special-case. Admission requires the delivery kind to
// equal the event kind, so for an event normalized as `unsupported` (a protocol
// notice, an encrypted reaction, an unknown message type) the plan fails with
// ErrInvalid. The inbox row is left leased, its lease expires, it is re-claimed,
// and the cycle repeats forever - the row is never completed, never quarantined,
// and never stops consuming inbox capacity.
func TestUnsupportedWhatsAppEventIsRetiredNotRequeued(t *testing.T) {
	coord, st, _, tgPort, _ := setupTestEnvironment(t)
	ctx := context.Background()
	chat := setupActiveChat(t, coord, st, "77477829441@s.whatsapp.net", -10012345, 10)

	at := time.Now()
	e := domain.Event{
		Key:    chat.WhatsAppJID + "/" + chat.WhatsAppJID + "/PROTO-1",
		Source: domain.WhatsApp,
		Kind:   domain.KindUnsupported,
		Chat:   chat.WhatsAppJID,
		Actor:  chat.WhatsAppJID,
		Target: &domain.MessageRef{Platform: domain.WhatsApp, Chat: chat.WhatsAppJID, Author: chat.WhatsAppJID, ID: "PROTO-1"},
		Version: domain.SourceVersion{
			Kind: "wa.message", Order: at.UnixMilli(), Tie: "PROTO-1", Digest: "digest-PROTO-1",
		},
		Metadata:   []byte(`{"source":"message","reason":"message-type"}`),
		Raw:        whatsappEnvelope("PROTO-1", chat.WhatsAppJID, chat.WhatsAppJID, false, at),
		OccurredAt: at,
	}
	admitted, err := st.Accept(ctx, e)
	if err != nil {
		t.Fatalf("accept unsupported: %v", err)
	}

	// The real loop polls on a short interval; a lease shorter than the test's
	// patience is what turns one rejection into an endless requeue cycle.
	for range 5 {
		_ = coord.StepInbox(ctx)
		if err := st.RecoverExpiredLeases(ctx, time.Now().Add(time.Hour)); err != nil {
			t.Fatalf("recover leases: %v", err)
		}
	}

	var state string
	if err := st.DB().QueryRowContext(ctx, "SELECT state FROM bridge_inbox WHERE id=?", admitted.InboxID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "done" && state != "quarantined" {
		t.Fatalf("an unsupported whatsapp event must be retired, not requeued forever; state=%q", state)
	}
	if len(tgPort.sentRequests) != 0 {
		t.Fatalf("retiring an unsupported event must not forward anything, got %d sends", len(tgPort.sentRequests))
	}
}

var _ = store.ErrNoWork
