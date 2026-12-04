package whatsapp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func messageFixture(id string, sender types.JID, raw *waE2E.Message) *events.Message {
	return (&events.Message{Info: types.MessageInfo{MessageSource: types.MessageSource{Chat: types.NewJID("120000", types.GroupServer), Sender: sender, IsGroup: true}, ID: id, Timestamp: time.Unix(1000, 0)}, RawMessage: raw}).UnwrapRaw()
}

func TestNormalizeReplyContexts(t *testing.T) {
	ctx := context.Background()
	d := deviceFixture(t, true)
	c, err := New(ctx, d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	pn := types.NewJID("15550000002", types.DefaultUserServer)
	lid := types.NewJID("900002", types.HiddenUserServer)
	if err := d.LIDs.PutLIDMapping(ctx, lid, pn); err != nil {
		t.Fatal(err)
	}
	info := &waE2E.ContextInfo{StanzaID: proto.String("QUOTED"), Participant: proto.String(types.NewADJID(lid.User, types.LIDDomain, 7).String()), RemoteJID: proto.String("120000@g.us")}
	cases := []struct {
		name string
		raw  *waE2E.Message
	}{
		{"text", &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("hello"), ContextInfo: info}}},
		{"image", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{ContextInfo: info}}},
		{"video", &waE2E.Message{VideoMessage: &waE2E.VideoMessage{ContextInfo: info}}},
		{"audio", &waE2E.Message{AudioMessage: &waE2E.AudioMessage{ContextInfo: info}}},
		{"document", &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{ContextInfo: info}}},
		{"sticker", &waE2E.Message{StickerMessage: &waE2E.StickerMessage{ContextInfo: info}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := messageFixture("EVENT", d.GetJID(), tc.raw)
			got, err := c.NormalizeEvent(ctx, m)
			if err != nil || len(got) != 1 || got[0].Text == nil || got[0].Text.ReplyTo == nil {
				t.Fatalf("missing reply: events=%+v err=%v", got, err)
			}
			want := domain.MessageRef{Platform: domain.WhatsApp, Chat: "120000@g.us", Author: pn.String(), ID: "QUOTED", Device: pn.String()}
			if *got[0].Text.ReplyTo != want || got[0].Validate() != nil {
				t.Fatalf("reply=%+v want=%+v", got[0].Text.ReplyTo, want)
			}
			var envelope rawEnvelope
			if json.Unmarshal(got[0].Raw, &envelope) != nil {
				t.Fatal("invalid raw envelope")
			}
			var original waE2E.Message
			if proto.Unmarshal(envelope.Payload, &original) != nil || !proto.Equal(&original, tc.raw) {
				t.Fatal("raw payload changed")
			}
			again, err := c.NormalizeEvent(ctx, m)
			if err != nil || len(again) != 1 || string(again[0].Raw) != string(got[0].Raw) || again[0].Key != got[0].Key || again[0].Version != got[0].Version {
				t.Fatal("normalization is not deterministic")
			}
		})
	}
}

func TestNormalizeReplyRejectsUnsafeReferences(t *testing.T) {
	ctx := context.Background()
	d := deviceFixture(t, true)
	c, err := New(ctx, d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		info *waE2E.ContextInfo
	}{
		{"missing participant", &waE2E.ContextInfo{StanzaID: proto.String("QUOTED")}},
		{"missing stanza", &waE2E.ContextInfo{Participant: proto.String("15550000002@s.whatsapp.net")}},
		{"cross chat", &waE2E.ContextInfo{StanzaID: proto.String("QUOTED"), Participant: proto.String("15550000002@s.whatsapp.net"), RemoteJID: proto.String("other@g.us")}},
		{"invalid participant", &waE2E.ContextInfo{StanzaID: proto.String("QUOTED"), Participant: proto.String("120000@g.us")}},
		{"invalid remote", &waE2E.ContextInfo{StanzaID: proto.String("QUOTED"), Participant: proto.String("15550000002@s.whatsapp.net"), RemoteJID: proto.String("invalid")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("hello"), ContextInfo: tc.info}}
			got, err := c.NormalizeEvent(ctx, messageFixture("EVENT", d.GetJID(), raw))
			if err != nil || len(got) != 1 || got[0].Text == nil || got[0].Text.ReplyTo != nil {
				t.Fatalf("unsafe reply: events=%+v err=%v", got, err)
			}
		})
	}
}

func TestNormalizeReplyDirectChat(t *testing.T) {
	ctx := context.Background()
	d := deviceFixture(t, true)
	c, err := New(ctx, d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	chat := types.NewJID("15550000002", types.DefaultUserServer)
	for _, tc := range []struct {
		name        string
		participant string
		want        bool
	}{
		{"peer", chat.String(), true},
		{"owner", d.GetJID().String(), true},
		{"unrelated", "15550000003@s.whatsapp.net", false},
		{"missing", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &waE2E.ContextInfo{StanzaID: proto.String("QUOTED"), Participant: proto.String(tc.participant)}
			raw := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("hello"), ContextInfo: info}}
			m := messageFixture("EVENT", chat, raw)
			m.Info.Chat = chat
			m.Info.IsGroup = false
			got, err := c.NormalizeEvent(ctx, m)
			if err != nil || len(got) != 1 || got[0].Text == nil || (got[0].Text.ReplyTo != nil) != tc.want {
				t.Fatalf("reply: events=%+v err=%v", got, err)
			}
		})
	}
}

func TestNormalizeOwnerOtherDeviceAndCanonicalMappedIdentity(t *testing.T) {
	d := deviceFixture(t, true)
	c, err := New(context.Background(), d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	pn := types.NewJID("15550000002", types.DefaultUserServer)
	lid := types.NewJID("900002", types.HiddenUserServer)
	if err := d.LIDs.PutLIDMapping(context.Background(), lid, pn); err != nil {
		t.Fatal(err)
	}
	for _, sender := range []types.JID{d.GetJID(), types.NewADJID(lid.User, types.LIDDomain, 7)} {
		m := messageFixture("ORIGINAL", sender, &waE2E.Message{DeviceSentMessage: &waE2E.DeviceSentMessage{DestinationJID: proto.String("120000@g.us"), Message: &waE2E.Message{Conversation: proto.String("private 🐈")}}})
		m.Info.IsFromMe = sender.User == d.GetJID().User
		got, err := c.NormalizeEvent(context.Background(), m)
		if err != nil || len(got) != 1 {
			t.Fatalf("normalize: %v", err)
		}
		e := got[0]
		want := pn.String()
		if m.Info.IsFromMe {
			want = d.GetJID().ToNonAD().String()
		}
		if e.Validate() != nil || e.Kind != domain.MessageCreate || e.Target.Author != want || e.Target.Device != want || e.Target.ID != "ORIGINAL" || e.Actor != want || e.Text.Text != "private 🐈" {
			t.Fatal("owner-other-device or verified alias lost")
		}
		var envelope rawEnvelope
		if err := json.Unmarshal(e.Raw, &envelope); err != nil {
			t.Fatal(err)
		}
		var original waE2E.Message
		if proto.Unmarshal(envelope.Payload, &original) != nil || original.GetDeviceSentMessage().GetMessage().GetConversation() != "private 🐈" || envelope.ID != "ORIGINAL" {
			t.Fatal("raw envelope lost")
		}
	}
}

func TestNormalizeHistoryEditRetainsEventIDBeforeParseRewrite(t *testing.T) {
	c, err := New(context.Background(), deviceFixture(t, true), Options{})
	if err != nil {
		t.Fatal(err)
	}
	chat := types.NewJID("120000", types.GroupServer)
	raw := c.client.BuildEdit(chat, "TARGET", &waE2E.Message{Conversation: proto.String("changed")})
	raw.GetEditedMessage().GetMessage().GetProtocolMessage().TimestampMS = proto.Int64(1234567)
	web := &waWeb.WebMessageInfo{Key: &waCommon.MessageKey{RemoteJID: proto.String(chat.String()), FromMe: proto.Bool(true), ID: proto.String("EDIT-EVENT")}, Message: raw, MessageTimestamp: proto.Uint64(2000)}
	m, err := c.client.ParseWebMessage(chat, web)
	if err != nil {
		t.Fatal(err)
	}
	if m.Info.ID != "TARGET" || m.Message.GetConversation() != "changed" {
		t.Fatal("fixture must exercise selected ParseWebMessage rewrite")
	}
	got, err := c.NormalizeEvent(context.Background(), m)
	if err != nil || len(got) != 1 {
		t.Fatalf("normalize: %v", err)
	}
	e := got[0]
	if e.Kind != domain.MessageEdit || e.Target.ID != "TARGET" || e.Version.Order != 1234567 || e.Version.Tie != "EDIT-EVENT" || e.Text.Text != "changed" {
		t.Fatal("raw edit target/event/version lost")
	}
	var envelope rawEnvelope
	if json.Unmarshal(e.Raw, &envelope) != nil || envelope.ID != "EDIT-EVENT" {
		t.Fatal("raw event ID rewritten")
	}
	if e.OccurredAt != time.UnixMilli(1234567) {
		t.Fatal("edit order must use protocol timestamp")
	}
}

func TestHistoryPolicyControlsHistoryImport(t *testing.T) {
	ctx := context.Background()
	chat := types.NewJID("120001", types.GroupServer)
	syncEvt := &events.HistorySync{
		Data: &waHistorySync.HistorySync{
			Conversations: []*waHistorySync.Conversation{{
				ID: proto.String(chat.String()),
				Messages: []*waHistorySync.HistorySyncMsg{{
					Message: &waWeb.WebMessageInfo{
						Key:              &waCommon.MessageKey{RemoteJID: proto.String(chat.String()), FromMe: proto.Bool(false), ID: proto.String("HIST-1"), Participant: proto.String("15550000003@s.whatsapp.net")},
						Message:          &waE2E.Message{Conversation: proto.String("history text")},
						MessageTimestamp: proto.Uint64(1000),
					},
					MsgOrderID: proto.Uint64(1),
				}},
			}},
		},
	}

	for _, tc := range []struct {
		policy string
		want   int
	}{
		{"none", 0},
		{"recent", 1},
	} {
		d := deviceFixture(t, true)
		c, err := New(ctx, d, Options{HistoryPolicy: tc.policy})
		if err != nil {
			t.Fatal(err)
		}

		c.network = &fakeNetwork{Client: c.client, connected: true}
		if _, err := c.network.ParseWebMessage(chat, syncEvt.Data.Conversations[0].Messages[0].Message); err != nil {
			t.Fatalf("fixture does not parse: %v", err)
		}

		got, err := c.NormalizeEvent(ctx, syncEvt)
		if err != nil {
			t.Fatalf("policy %s: NormalizeEvent: %v", tc.policy, err)
		}
		if len(got) != tc.want {
			t.Fatalf("policy %s imported %d events, want %d", tc.policy, len(got), tc.want)
		}
	}
}

func TestNormalizeHistorySyncChronologicalOrder(t *testing.T) {
	c, err := New(context.Background(), deviceFixture(t, true), Options{})
	if err != nil {
		t.Fatal(err)
	}
	chat := types.NewJID("120000", types.GroupServer)
	sender := types.NewJID("15550000002", types.DefaultUserServer)

	makeWebMsg := func(id, text string, ts uint64) *waWeb.WebMessageInfo {
		raw := &waE2E.Message{Conversation: proto.String(text)}
		return &waWeb.WebMessageInfo{
			Key: &waCommon.MessageKey{
				RemoteJID:   proto.String(chat.String()),
				FromMe:      proto.Bool(false),
				ID:          proto.String(id),
				Participant: proto.String(sender.String()),
			},
			Message:          raw,
			MessageTimestamp: proto.Uint64(ts),
		}
	}

	m3 := makeWebMsg("MSG-3", "third message (newest)", 3000)
	m1 := makeWebMsg("MSG-1", "first message (oldest)", 1000)
	m2 := makeWebMsg("MSG-2", "second message (middle)", 2000)

	syncEvt := &events.HistorySync{
		Data: &waHistorySync.HistorySync{
			Conversations: []*waHistorySync.Conversation{
				{
					ID: proto.String(chat.String()),
					Messages: []*waHistorySync.HistorySyncMsg{
						{Message: m3, MsgOrderID: proto.Uint64(3)},
						{Message: m1, MsgOrderID: proto.Uint64(1)},
						{Message: m2, MsgOrderID: proto.Uint64(2)},
					},
				},
			},
		},
	}

	events, err := c.NormalizeEvent(context.Background(), syncEvt)
	if err != nil {
		t.Fatalf("NormalizeEvent failed: %v", err)
	}

	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d", len(events))
	}

	expectedOrder := []string{"first message (oldest)", "second message (middle)", "third message (newest)"}
	expectedTimestamps := []int64{1000 * 1000, 2000 * 1000, 3000 * 1000}

	for i, ev := range events {
		if ev.Text.Text != expectedOrder[i] {
			t.Errorf("at index %d: expected text %q, got %q", i, expectedOrder[i], ev.Text.Text)
		}
		if ev.OccurredAt.Unix() != int64(expectedTimestamps[i]/1000) {
			t.Errorf("at index %d: expected timestamp %d, got %d", i, expectedTimestamps[i]/1000, ev.OccurredAt.Unix())
		}
	}

	if _, ok := c.knownChats.Load(chat.String()); !ok {
		t.Fatalf("expected chat %s in knownChats", chat.String())
	}
}

func TestNormalizeSystemEvents(t *testing.T) {
	c, err := New(context.Background(), deviceFixture(t, true), Options{})
	if err != nil {
		t.Fatal(err)
	}
	groupJID := types.NewJID("120001", types.GroupServer)
	userJID := types.NewJID("15550000003", types.DefaultUserServer)

	grpEvt := &events.GroupInfo{
		JID:  groupJID,
		Join: []types.JID{userJID},
		Name: &types.GroupName{Name: "New Group Title"},
	}
	evs, err := c.NormalizeEvent(context.Background(), grpEvt)
	if err != nil {
		t.Fatalf("NormalizeEvent GroupInfo failed: %v", err)
	}
	if len(evs) != 2 {
		t.Fatalf("expected 2 system events, got %d", len(evs))
	}
	if !strings.Contains(evs[0].Text.Text, "присоединился") {
		t.Errorf("expected join message, got %s", evs[0].Text.Text)
	}
	if !strings.Contains(evs[1].Text.Text, "New Group Title") {
		t.Errorf("expected rename message, got %s", evs[1].Text.Text)
	}

	callEvt := &events.CallOffer{
		BasicCallMeta: types.BasicCallMeta{
			From:   userJID,
			CallID: "call-xyz-123",
		},
	}
	callEvs, err := c.NormalizeEvent(context.Background(), callEvt)
	if err != nil {
		t.Fatalf("NormalizeEvent CallOffer failed: %v", err)
	}
	if len(callEvs) != 1 || !strings.Contains(callEvs[0].Text.Text, "Входящий звонок") {
		t.Fatalf("expected incoming call event, got: %+v", callEvs)
	}

	termEvt := &events.CallTerminate{
		BasicCallMeta: types.BasicCallMeta{
			From:   userJID,
			CallID: "call-xyz-123",
		},
		Reason: "timeout",
	}
	termEvs, err := c.NormalizeEvent(context.Background(), termEvt)
	if err != nil {
		t.Fatalf("NormalizeEvent CallTerminate failed: %v", err)
	}
	if len(termEvs) != 1 || !strings.Contains(termEvs[0].Text.Text, "Звонок завершен (timeout)") {
		t.Fatalf("expected call terminate event, got: %+v", termEvs)
	}
}

func TestNormalizeIgnoresStatusBroadcastAndNewsletters(t *testing.T) {
	c, err := New(context.Background(), deviceFixture(t, true), Options{})
	if err != nil {
		t.Fatal(err)
	}

	raw := &waE2E.Message{Conversation: proto.String("story update")}
	sender := types.NewJID("15550000002", types.DefaultUserServer)

	for _, chat := range []types.JID{
		types.StatusBroadcastJID,
		types.NewJID("1234567890", types.BroadcastServer),
		types.NewJID("1234567890", types.NewsletterServer),
	} {
		msg := &events.Message{
			Info: types.MessageInfo{
				MessageSource: types.MessageSource{
					Chat:   chat,
					Sender: sender,
				},
				ID:        "BROADCAST-1",
				Timestamp: time.Unix(1000, 0),
			},
			RawMessage: raw,
		}
		got, err := c.NormalizeEvent(context.Background(), msg)
		if err != nil {
			t.Fatalf("normalize broadcast chat %s failed: %v", chat, err)
		}
		if len(got) != 0 {
			t.Fatalf("broadcast chat %s must be ignored, got: %+v", chat, got)
		}
	}
}

func TestNormalizeSelfLIDRetainsLegacyIdentity(t *testing.T) {
	ctx := context.Background()
	d := deviceFixture(t, true)
	c, err := New(ctx, d, Options{})
	if err != nil {
		t.Fatal(err)
	}
	d.LIDs = nil
	self := d.LID.ToNonAD()
	raw := &waE2E.Message{Conversation: proto.String("hello")}
	m := messageFixture("SELF", self, raw)
	m.Info.IsFromMe = true
	got, err := c.NormalizeEvent(ctx, m)
	if err != nil || len(got) != 1 {
		t.Fatalf("normalize: %v", err)
	}
	if got[0].Actor != self.String() || got[0].Target.Author != self.String() || !strings.Contains(got[0].Key, "/"+self.String()+"/") {
		t.Fatalf("self LID identity changed: actor=%q target=%q key=%q", got[0].Actor, got[0].Target.Author, got[0].Key)
	}
	reply := &waE2E.ContextInfo{StanzaID: proto.String("SELF"), Participant: proto.String(self.String())}
	for _, chat := range []types.JID{m.Info.Chat, types.NewJID("15550000002", types.DefaultUserServer)} {
		ref, err := c.replyFromContext(ctx, chat, reply)
		if err != nil || ref == nil || ref.Author != self.String() {
			t.Fatalf("self LID reply = %#v, %v", ref, err)
		}
	}
}
