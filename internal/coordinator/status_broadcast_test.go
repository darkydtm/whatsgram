package coordinator

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
)

func TestStatusBroadcastEventIsRetiredWithoutTopicCreation(t *testing.T) {
	coord, st, tgPort, _, _ := setupTestEnvironment(t)
	ctx := context.Background()

	if _, err := coord.EnsureTopic(ctx, "status@broadcast", ""); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("EnsureTopic on status@broadcast must return ErrInvalid, got: %v", err)
	}

	at := time.Now()
	e := domain.Event{
		Key:        "status@broadcast/15550000002@s.whatsapp.net/STATUS-1",
		Source:     domain.WhatsApp,
		Kind:       domain.MessageCreate,
		Chat:       "status@broadcast",
		Actor:      "15550000002@s.whatsapp.net",
		Target:     &domain.MessageRef{Platform: domain.WhatsApp, Chat: "status@broadcast", Author: "15550000002@s.whatsapp.net", ID: "STATUS-1"},
		OccurredAt: at,
		Raw:        whatsappEnvelope("STATUS-1", "status@broadcast", "15550000002@s.whatsapp.net", false, at),
		Version: domain.SourceVersion{
			Kind: "wa.message", Order: at.UnixMilli(), Tie: "STATUS-1", Digest: "digest-STATUS-1",
		},
		Text: &domain.TextContent{Text: "Story caption"},
	}

	admitted, err := st.Accept(ctx, e)
	if err != nil {
		t.Fatalf("accept status broadcast: %v", err)
	}

	if err := coord.StepInbox(ctx); err != nil {
		t.Fatalf("step inbox: %v", err)
	}

	var state string
	if err := st.DB().QueryRowContext(ctx, "SELECT state FROM bridge_inbox WHERE id=?", admitted.InboxID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "done" {
		t.Fatalf("status broadcast event must be marked done, got: %s", state)
	}

	if len(tgPort.createdTopics) != 0 {
		t.Fatalf("no topics must be created for status@broadcast, got: %+v", tgPort.createdTopics)
	}
}
