package whatsapp

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
	bridgeStore "github.com/darkydtm/whatsgram/internal/store"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func deviceFixture(t *testing.T, paired bool) *store.Device {
	t.Helper()
	s, err := bridgeStore.Open(context.Background(), filepath.Join(t.TempDir(), "fixture.db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	d := s.SessionStore().NewDevice()
	if paired {
		id := types.NewJID("15550000001", types.DefaultUserServer)
		d.ID = &id
		d.LID = types.NewJID("900001", types.HiddenUserServer)
		d.Account = &waAdv.ADVSignedDeviceIdentity{Details: []byte{}, AccountSignature: make([]byte, 64), AccountSignatureKey: make([]byte, 32), DeviceSignature: make([]byte, 64)}
		if err := d.Save(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

type fakeNetwork struct {
	*whatsmeow.Client
	connected bool
	loggedIn  bool
	sends     int
	to        types.JID
	message   *waE2E.Message
	extra     whatsmeow.SendRequestExtra
	response  whatsmeow.SendResponse
	groups    []*types.GroupInfo
	err       error
}

func (f *fakeNetwork) IsConnected() bool { return f.connected }
func (f *fakeNetwork) IsLoggedIn() bool {
	if f.loggedIn {
		return true
	}
	if f.Client != nil && f.Client.Store != nil && f.Client.Store.ID != nil && !f.Client.Store.ID.IsEmpty() {
		return f.connected
	}
	return false
}
func (f *fakeNetwork) ConnectContext(context.Context) error {
	if f.err != nil {
		return f.err
	}
	f.connected = true
	return nil
}
func (f *fakeNetwork) GetJoinedGroups(context.Context) ([]*types.GroupInfo, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.groups, nil
}
func (f *fakeNetwork) GetGroupInfo(_ context.Context, jid types.JID) (*types.GroupInfo, error) {
	if f.err != nil {
		return nil, f.err
	}
	for _, g := range f.groups {
		if g != nil && g.JID.ToNonAD() == jid.ToNonAD() {
			return g, nil
		}
	}
	return nil, errors.New("group not found")
}
func (f *fakeNetwork) SendMessage(_ context.Context, to types.JID, m *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	f.sends++
	f.to, f.message, f.extra = to, m, extra[0]
	return f.response, f.err
}
func (f *fakeNetwork) Download(_ context.Context, _ whatsmeow.DownloadableMessage) ([]byte, error) {
	return []byte("fake-downloaded-image"), nil
}
func (f *fakeNetwork) Upload(_ context.Context, _ []byte, _ whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	return whatsmeow.UploadResponse{URL: "https://example.com/fake", DirectPath: "/fake", MediaKey: []byte("fake-key"), FileEncSHA256: []byte("enc"), FileSHA256: []byte("sha"), FileLength: 100}, nil
}

func TestSendTextUsesPersistedIDAndRealReplyProto(t *testing.T) {
	d := deviceFixture(t, true)
	c, err := New(context.Background(), d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if c.client.IsConnected() || !c.client.SynchronousAck || !c.client.EnableDecryptedEventBuffer {
		t.Fatal("constructor must be offline with durable admission flags")
	}
	f := &fakeNetwork{Client: c.client, connected: true, response: whatsmeow.SendResponse{ID: "PERSISTED", Sender: d.GetJID(), Timestamp: time.Unix(1000, 0)}}
	c.network = f
	reply := domain.MessageRef{Platform: domain.WhatsApp, Chat: "120000@g.us", Author: "15550000002@s.whatsapp.net", ID: "ORIGINAL"}
	r, err := c.SendText(context.Background(), domain.SendTextRequest{OperationKey: "op", WhatsAppSendID: "PERSISTED", WhatsAppChat: reply.Chat, Content: domain.TextContent{Text: "hello 🐈", ReplyTo: &reply}})
	if err != nil {
		t.Fatal(err)
	}
	ci := f.message.GetExtendedTextMessage().GetContextInfo()
	if f.extra.ID != "PERSISTED" || f.to.String() != reply.Chat || ci.GetStanzaID() != reply.ID || ci.GetParticipant() != reply.Author || ci.GetRemoteJID() != reply.Chat {
		t.Fatal("persisted ID or original reply scope changed")
	}
	if len(r.Parts) != 1 || r.Parts[0].Ref.ID != "PERSISTED" || r.Parts[0].Ref.Author != d.GetJID().ToNonAD().String() || !r.Parts[0].BridgeOwned || r.Parts[0].Capabilities != domain.CanEditText|domain.CanRevoke|domain.CanReact {
		t.Fatalf("incorrect delivered part: %+v", r.Parts)
	}
	if r.AcceptedAt != f.response.Timestamp {
		t.Fatal("acceptance must use response timestamp")
	}
	id := c.AllocateSendID()
	if id == "" || id == c.AllocateSendID() {
		t.Fatal("real GenerateMessageID must allocate distinct IDs")
	}
}

func TestSendAndReceivedSelfLIDUseSameIdentity(t *testing.T) {
	for _, mapped := range []bool{false, true} {
		name := "unmapped"
		if mapped {
			name = "mapped"
		}
		t.Run(name, func(t *testing.T) {
			d := deviceFixture(t, true)
			ctx := context.Background()
			c, err := New(ctx, d, Options{})
			if err != nil {
				t.Fatal(err)
			}
			want := d.LID.ToNonAD().String()
			if mapped {
				if err := d.LIDs.PutLIDMapping(ctx, d.LID, d.GetJID().ToNonAD()); err != nil {
					t.Fatal(err)
				}
				want = d.GetJID().ToNonAD().String()
			} else {
				d.LIDs = nil
			}
			c.network = &fakeNetwork{Client: c.client, connected: true, response: whatsmeow.SendResponse{ID: "SAVED", Sender: d.LID}}
			result, err := c.SendText(ctx, domain.SendTextRequest{OperationKey: "op", WhatsAppSendID: "SAVED", WhatsAppChat: "120000@g.us", Content: domain.TextContent{Text: "hello"}})
			if err != nil || len(result.Parts) != 1 {
				t.Fatalf("send result: %#v, %v", result.Parts, err)
			}
			sent := result.Parts[0].Ref
			if sent.Author != want || sent.Device != d.LID.String() {
				t.Fatalf("send author=%q device=%q", sent.Author, sent.Device)
			}
			m := messageFixture("SAVED", d.LID, &waE2E.Message{Conversation: proto.String("hello")})
			m.Info.IsFromMe = true
			received, err := c.NormalizeEvent(ctx, m)
			if err != nil || len(received) != 1 || received[0].Target == nil {
				t.Fatalf("receive: %#v, %v", received, err)
			}
			ref := received[0].Target
			if ref.Platform != sent.Platform || ref.Chat != sent.Chat || ref.Author != sent.Author || ref.ID != sent.ID {
				t.Fatalf("send and receive identities differ: %#v %#v", sent, *ref)
			}
			reply, err := c.replyFromContext(ctx, m.Info.Chat, &waE2E.ContextInfo{StanzaID: proto.String("SAVED"), Participant: proto.String(d.LID.String())})
			if err != nil || reply == nil || reply.Author != sent.Author || reply.Chat != sent.Chat || reply.ID != sent.ID {
				t.Fatalf("reply target differs from send: %#v, %v", reply, err)
			}
		})
	}
}

func TestSendMediaReply(t *testing.T) {
	d := deviceFixture(t, true)
	c, err := New(context.Background(), d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeNetwork{Client: c.client, connected: true, response: whatsmeow.SendResponse{ID: "PERSISTED", Sender: d.GetJID()}}
	c.network = f
	reply := domain.MessageRef{Platform: domain.WhatsApp, Chat: "120000@g.us", Author: "15550000002@s.whatsapp.net", ID: "ORIGINAL"}
	check := func(ci *waE2E.ContextInfo) {
		t.Helper()
		if ci.GetStanzaID() != reply.ID || ci.GetParticipant() != reply.Author || ci.GetRemoteJID() != reply.Chat {
			t.Fatalf("incorrect reply context: %v", ci)
		}
	}
	if _, err := c.SendPhoto(context.Background(), domain.SendPhotoRequest{OperationKey: "op", WhatsAppSendID: "PERSISTED", WhatsAppChat: reply.Chat, Data: []byte("photo"), ReplyTo: &reply}); err != nil {
		t.Fatal(err)
	}
	check(f.message.GetImageMessage().GetContextInfo())
	for _, kind := range []domain.MediaKind{domain.MediaPhoto, domain.MediaVideo, domain.MediaAnimation, domain.MediaAudio, domain.MediaVoice, domain.MediaSticker, domain.MediaDocument} {
		t.Run(string(kind), func(t *testing.T) {
			if _, err := c.SendMedia(context.Background(), domain.SendMediaRequest{OperationKey: "op", WhatsAppSendID: "PERSISTED", WhatsAppChat: reply.Chat, Media: domain.MediaRef{Kind: kind, Caption: "caption"}, Data: []byte("media"), ReplyTo: &reply}); err != nil {
				t.Fatal(err)
			}
			var ci *waE2E.ContextInfo
			switch kind {
			case domain.MediaPhoto:
				ci = f.message.GetImageMessage().GetContextInfo()
			case domain.MediaVideo, domain.MediaAnimation:
				ci = f.message.GetVideoMessage().GetContextInfo()
			case domain.MediaAudio, domain.MediaVoice:
				ci = f.message.GetAudioMessage().GetContextInfo()
			case domain.MediaSticker:
				ci = f.message.GetStickerMessage().GetContextInfo()
			case domain.MediaDocument:
				ci = f.message.GetDocumentMessage().GetContextInfo()
			}
			check(ci)
		})
	}
	for _, invalid := range []domain.MessageRef{
		{Platform: domain.WhatsApp, Chat: "other@g.us", Author: reply.Author, ID: reply.ID},
		{Platform: domain.Telegram, Chat: reply.Chat, Author: reply.Author, ID: reply.ID},
		{Platform: domain.WhatsApp, Chat: reply.Chat, Author: "invalid", ID: reply.ID},
	} {
		if _, err := c.SendMedia(context.Background(), domain.SendMediaRequest{OperationKey: "op", WhatsAppSendID: "PERSISTED", WhatsAppChat: reply.Chat, Media: domain.MediaRef{Kind: domain.MediaSticker}, Data: []byte("media"), ReplyTo: &invalid}); err != nil {
			t.Fatal(err)
		}
		if f.message.GetStickerMessage().GetContextInfo() != nil {
			t.Error("unsafe reply attached")
		}
	}
}

func TestSendTextRejectsMissingIDBeforeTransport(t *testing.T) {
	c, err := New(context.Background(), deviceFixture(t, true), Options{})
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeNetwork{Client: c.client, connected: true}
	c.network = f
	_, err = c.SendText(context.Background(), domain.SendTextRequest{OperationKey: "op", WhatsAppChat: "120000@g.us", Content: domain.TextContent{Text: "hello"}})
	var ae domain.AdapterError
	if !errors.As(err, &ae) || ae.Class != domain.Permanent || f.sends != 0 {
		t.Fatal("missing durable ID must fail before transport")
	}
}

func TestDiscoverChats(t *testing.T) {
	d := deviceFixture(t, true)
	c, err := New(context.Background(), d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	userJID := types.NewJID("15551234567", types.DefaultUserServer)
	if err := d.Contacts.PutContactName(context.Background(), userJID, "Alice", "Alice Smith"); err != nil {
		t.Fatal(err)
	}

	groupJID := types.NewJID("120363000000000000", types.GroupServer)
	fn := &fakeNetwork{
		Client:    c.client,
		connected: true,
		groups: []*types.GroupInfo{
			{
				JID:       groupJID,
				GroupName: types.GroupName{Name: "Test Group"},
				Participants: []types.GroupParticipant{
					{JID: userJID},
				},
			},
		},
	}
	c.network = fn
	candidates, err := c.DiscoverChats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 2 {
		t.Fatalf("expected 2 candidates (group and contact), got %d: %+v", len(candidates), candidates)
	}

	contactMeta, err := c.GetContactMeta(context.Background(), userJID.String())
	if err != nil {
		t.Fatalf("GetContactMeta failed: %v", err)
	}
	if contactMeta.Name != "Alice Smith" || contactMeta.Phone != "+15551234567" {
		t.Fatalf("unexpected contact meta: %+v", contactMeta)
	}

	commonGroups, err := c.GetCommonGroups(context.Background(), userJID.String())
	if err != nil {
		t.Fatalf("GetCommonGroups failed: %v", err)
	}
	if len(commonGroups) != 1 || commonGroups[0].Name != "Test Group" {
		t.Fatalf("unexpected common groups: %+v", commonGroups)
	}

	groupMeta, err := c.GetGroupMeta(context.Background(), groupJID.String())
	if err != nil {
		t.Fatalf("GetGroupMeta failed: %v", err)
	}
	if groupMeta.Name != "Test Group" || len(groupMeta.Participants) != 1 || groupMeta.Participants[0].Name != "Alice Smith" {
		t.Fatalf("unexpected group meta: %+v", groupMeta)
	}

	nonContactJID := "15559998888@s.whatsapp.net"
	c.rememberChat(nonContactJID, "Unknown Sender")
	c.rememberChat("status@broadcast", "Status Broadcast")
	c.rememberChat("1234567890@newsletter", "Channel")
	candidatesWithKnown, err := c.DiscoverChats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(candidatesWithKnown) != 3 {
		t.Fatalf("expected 3 candidates including known chat, got %d", len(candidatesWithKnown))
	}
}

func TestFormatContactPhoneAndTitleLIDHandling(t *testing.T) {
	lidJID := types.NewJID("104829375028475", types.HiddenUserServer)
	pnJID := types.NewJID("15551234567", types.DefaultUserServer)

	infoEmpty := types.ContactInfo{}
	if phone := FormatContactPhone(infoEmpty, lidJID); phone != "" {
		t.Fatalf("expected empty phone for LID JID, got %s", phone)
	}

	if phone := FormatContactPhone(infoEmpty, pnJID); phone != "+15551234567" {
		t.Fatalf("expected +15551234567 for PN JID, got %s", phone)
	}

	infoFullName := types.ContactInfo{FullName: "Full Name", PushName: "Push Name"}
	if title := FormatContactTitle(infoFullName, pnJID); title != "Full Name" {
		t.Fatalf("expected Full Name, got %s", title)
	}

	infoPushOnly := types.ContactInfo{PushName: "Push Name"}
	if title := FormatContactTitle(infoPushOnly, pnJID); title != "Push Name" {
		t.Fatalf("expected Push Name, got %s", title)
	}

	infoPhoneOnly := types.ContactInfo{}
	if title := FormatContactTitle(infoPhoneOnly, pnJID); title != "+15551234567" {
		t.Fatalf("expected +15551234567, got %s", title)
	}

	if title := FormatContactTitle(infoPhoneOnly, lidJID); title != lidJID.ToNonAD().String() {
		t.Fatalf("expected %s, got %s", lidJID.ToNonAD().String(), title)
	}
}
