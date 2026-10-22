package whatsapp

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
	bridgeStore "github.com/darkydtm/whatsgram/internal/store"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// TestRedeliveryInAnotherAddressingModeIsNotAConflict reproduces the production
// admission_conflict burst. WhatsApp redelivers an unacknowledged stanza, and the
// retry can arrive in the other addressing mode: the first delivery names the
// sender by LID, the retry by phone number. Both canonicalize to the same author,
// so they share one dedupe key, but the durable bytes carried the raw address and
// therefore differed - the store answered ErrConflict, the handler reported
// failure, and the stanza was redelivered forever.
func TestRedeliveryInAnotherAddressingModeIsNotAConflict(t *testing.T) {
	d := deviceFixture(t, true)
	ctx := context.Background()
	if err := d.LIDs.PutLIDMapping(ctx, types.NewJID("900777", types.HiddenUserServer), types.NewJID("15550000777", types.DefaultUserServer)); err != nil {
		t.Fatal(err)
	}
	c, err := New(ctx, d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	st, err := bridgeStore.Open(ctx, filepath.Join(t.TempDir(), "admission.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	raw := &waE2E.Message{Conversation: proto.String("hi")}
	at := time.Unix(1700000000, 0)
	lid := types.NewJID("900777", types.HiddenUserServer)
	pn := types.NewJID("15550000777", types.DefaultUserServer)

	byLID, err := c.normalizeMessage(ctx, &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: lid, Sender: lid, SenderAlt: pn},
			ID:            "ADDR-1",
			Timestamp:     at,
		},
		RawMessage: raw,
	})
	if err != nil || len(byLID) != 1 {
		t.Fatalf("lid delivery: %v %d", err, len(byLID))
	}
	byPN, err := c.normalizeMessage(ctx, &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: pn, Sender: pn, RecipientAlt: lid},
			ID:            "ADDR-1",
			Timestamp:     at,
		},
		RawMessage: raw,
	})
	if err != nil || len(byPN) != 1 {
		t.Fatalf("pn delivery: %v %d", err, len(byPN))
	}

	first, err := st.Accept(ctx, byLID[0])
	if err != nil || !first.Inserted {
		t.Fatalf("first admission: %+v %v", first, err)
	}
	second, err := st.Accept(ctx, byPN[0])
	if err != nil {
		t.Fatalf("the same message in the other addressing mode must not fail admission: %v\nlid raw:  %s\npn raw:   %s\nlid meta: %s\npn meta:  %s", err, byLID[0].Raw, byPN[0].Raw, byLID[0].Metadata, byPN[0].Metadata)
	}
	if second.Inserted || second.InboxID != first.InboxID {
		t.Fatalf("redelivery must resolve to the existing row: %+v", second)
	}
}

var _ = domain.WhatsApp
