package coordinator

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
	"github.com/darkydtm/whatsgram/internal/store"
)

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
