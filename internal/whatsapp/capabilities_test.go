package whatsapp

import (
	"context"
	"testing"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
	"go.mau.fi/whatsmeow"
)

// A photo part must not claim CanEditText. EditOwnText rebuilds a text body, so a
// caption revision planned against a photo used to be accepted by the coordinator
// and then fail in the adapter, leaving the old caption in place.
func TestMediaPartsDoNotAdvertiseTextEditing(t *testing.T) {
	d := deviceFixture(t, true)
	c, err := New(context.Background(), d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeNetwork{Client: c.client, connected: true, response: whatsmeow.SendResponse{ID: "PERSISTED", Sender: d.GetJID(), Timestamp: time.Unix(1000, 0)}}
	c.network = f

	result, err := c.SendPhoto(context.Background(), domain.SendPhotoRequest{
		OperationKey:   "op",
		WhatsAppSendID: "PERSISTED",
		WhatsAppChat:   "120000@g.us",
		Data:           []byte("jpeg"),
		Caption:        "caption",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Parts) != 1 {
		t.Fatalf("parts = %d, want 1", len(result.Parts))
	}
	got := result.Parts[0].Capabilities
	if got&domain.CanEditText != 0 {
		t.Fatal("photo part advertises CanEditText, which the adapter cannot honour")
	}
	if got&domain.CanEditCaption != 0 {
		t.Fatal("photo part advertises CanEditCaption, which the adapter cannot honour")
	}
	if got != domain.CanRevoke|domain.CanReact {
		t.Fatalf("capabilities = %d, want revoke and react only", got)
	}
}
