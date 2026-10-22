package whatsapp

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
	bridgeStore "github.com/darkydtm/whatsgram/internal/store"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// A message can be delivered twice: live over the stream and again inside a
// history sync. Dedupe keys both deliveries to one inbox row, and the row is only
// accepted twice when the stored bytes are identical. They were not - the history
// path added a partial flag, the live stanza carried the LID/PN alternate address,
// and the two disagreed on whether the sender JID keeps its device suffix - so
// the replay failed as a conflict, the handler returned failure, and WhatsApp kept
// redelivering. On the wire that is a burst of admission diagnostics after every
// reconnect.
func sameMessageDeliveries(t *testing.T, c *Client, chat, liveSender, historySender types.JID, id string, second int64, text string) (domain.Event, domain.Event) {
	t.Helper()
	ctx := context.Background()
	raw := &waE2E.Message{Conversation: proto.String(text)}
	live, err := c.NormalizeEvent(ctx, &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: liveSender, IsGroup: true},
			ID:            id,
			Timestamp:     time.Unix(second, 0),
		},
		RawMessage: raw,
	})
	if err != nil || len(live) != 1 {
		t.Fatalf("live normalization: %v %d", err, len(live))
	}
	history, err := c.NormalizeEvent(ctx, &events.HistorySync{Data: &waHistorySync.HistorySync{
		Conversations: []*waHistorySync.Conversation{{
			ID: proto.String(chat.String()),
			Messages: []*waHistorySync.HistorySyncMsg{{
				Message: &waWeb.WebMessageInfo{
					Key:              &waCommon.MessageKey{RemoteJID: proto.String(chat.String()), FromMe: proto.Bool(false), ID: proto.String(id), Participant: proto.String(historySender.String())},
					Message:          raw,
					MessageTimestamp: proto.Uint64(uint64(second)),
				},
				MsgOrderID: proto.Uint64(1),
			}},
		}},
	}})
	if err != nil || len(history) != 1 {
		t.Fatalf("history normalization: %v %d", err, len(history))
	}
	return live[0], history[0]
}

func admitTwice(t *testing.T, live, history domain.Event) (domain.Admission, domain.Admission, error) {
	t.Helper()
	ctx := context.Background()
	s, err := bridgeStore.Open(ctx, filepath.Join(t.TempDir(), "admission.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	first, err := s.Accept(ctx, live)
	if err != nil || !first.Inserted {
		t.Fatalf("live admission: %+v %v", first, err)
	}
	second, err := s.Accept(ctx, history)
	return first, second, err
}

func TestHistoryReplayOfAdmittedMessageIsNotAConflict(t *testing.T) {
	c, err := New(context.Background(), deviceFixture(t, true), Options{})
	if err != nil {
		t.Fatal(err)
	}
	c.network = &fakeNetwork{Client: c.client, connected: true}
	chat := types.NewJID("120002", types.GroupServer)
	sender := types.NewJID("15550000009", types.DefaultUserServer)

	live, history := sameMessageDeliveries(t, c, chat, sender, sender, "DUP-1", 2000, "same message")
	first, second, err := admitTwice(t, live, history)
	if err != nil {
		t.Fatalf("history replay of an admitted message must not fail admission: %v", err)
	}
	if second.Inserted || second.InboxID != first.InboxID {
		t.Fatalf("history replay must resolve to the existing row: %+v", second)
	}
}

func TestHistoryReplayIgnoresDeviceSuffixOnSender(t *testing.T) {
	c, err := New(context.Background(), deviceFixture(t, true), Options{})
	if err != nil {
		t.Fatal(err)
	}
	c.network = &fakeNetwork{Client: c.client, connected: true}
	chat := types.NewJID("120020", types.GroupServer)

	// A live stanza names the sending device; a history entry cannot.
	live, history := sameMessageDeliveries(t, c, chat, types.NewADJID("15550000030", 0, 12), types.NewJID("15550000030", types.DefaultUserServer), "DEV-1", 5000, "dev")
	first, second, err := admitTwice(t, live, history)
	if err != nil || second.Inserted || second.InboxID != first.InboxID {
		t.Fatalf("device suffix must not split identity: %+v %v", second, err)
	}
}

func TestHistoryReplayIgnoresAlternateAddress(t *testing.T) {
	c, err := New(context.Background(), deviceFixture(t, true), Options{})
	if err != nil {
		t.Fatal(err)
	}
	c.network = &fakeNetwork{Client: c.client, connected: true}
	chat := types.NewJID("120010", types.GroupServer)

	// The live stanza carries the LID/PN pair; ParseWebMessage has no equivalent.
	live, history := sameMessageDeliveries(t, c, chat, types.NewJID("15550000020", types.HiddenUserServer), types.NewJID("15550000020", types.HiddenUserServer), "SAME-1", 4000, "same")
	if string(live.Raw) != string(history.Raw) || string(live.Metadata) != string(history.Metadata) {
		t.Fatalf("both paths must store identical bytes\nlive:    %s %s\nhistory: %s %s", live.Raw, live.Metadata, history.Raw, history.Metadata)
	}
	if live.Key != history.Key || live.Version != history.Version {
		t.Fatalf("identity differs: %q/%+v vs %q/%+v", live.Key, live.Version, history.Key, history.Version)
	}
	first, second, err := admitTwice(t, live, history)
	if err != nil || second.Inserted || second.InboxID != first.InboxID {
		t.Fatalf("alternate address must not split identity: %+v %v", second, err)
	}
}

// The operator only sees the diagnostic code, so a store rejection must be
// distinguishable from any other admission failure without printing the error.
func TestAdmissionDiagnosticNamesTheStoreRejection(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{bridgeStore.ErrConflict, "admission_conflict"},
		{bridgeStore.ErrSaturated, "admission_saturated"},
		{bridgeStore.ErrBusy, "admission_busy"},
		{context.Canceled, "admission_canceled"},
		{context.DeadlineExceeded, "admission_canceled"},
		{fakeStoreError{}, "admission_failed"},
	} {
		if got := admissionCode(tc.err); got != tc.want {
			t.Fatalf("admissionCode(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
	var out bytes.Buffer
	c, err := New(context.Background(), deviceFixture(t, true), Options{Logger: slog.New(slog.NewJSONHandler(&out, nil))})
	if err != nil {
		t.Fatal(err)
	}
	c.handle(context.Background(), func(context.Context, domain.Event) (domain.Admission, error) {
		return domain.Admission{}, bridgeStore.ErrConflict
	}, messageFixture("EVENT", c.device.GetJID(), &waE2E.Message{Conversation: proto.String("text")}), make(chan struct{}, 1))
	if !bytes.Contains(out.Bytes(), []byte("admission_conflict")) || bytes.Contains(out.Bytes(), []byte("source state conflict")) {
		t.Fatalf("diagnostic must name the class without echoing the raw error: %s", out.String())
	}
}

type fakeStoreError struct{}

func (fakeStoreError) Error() string { return "synthetic" }
