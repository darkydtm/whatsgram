package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/darkydtm/whatsgram/internal/config"
	"github.com/darkydtm/whatsgram/internal/domain"
)

const testToken = "901:synthetic-only"

func testConfig(endpoint string) config.Telegram {
	return config.Telegram{Token: config.NewSecret(testToken), ChatID: -10042, AllowedUserIDs: []int64{12, 20}, Endpoint: endpoint, LocalAPI: true}
}

func writeOK(w http.ResponseWriter, result string) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"ok":true,"result":%s}`, result)
}

func initialization(w http.ResponseWriter, r *http.Request) bool {
	switch r.URL.Path {
	case "/bot" + testToken + "/getMe":
		writeOK(w, `{"id":901,"is_bot":true,"first_name":"fixture"}`)
	case "/bot" + testToken + "/getChat":
		writeOK(w, `{"id":-10042,"type":"supergroup","is_forum":true}`)
	case "/bot" + testToken + "/getChatMember":
		writeOK(w, `{"status":"administrator","user":{"id":901,"is_bot":true},"can_manage_topics":true,"can_delete_messages":true}`)
	default:
		return false
	}
	return true
}

func TestSendTextUsesSelectedClientAndNativeIdentity(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		if initialization(w, r) {
			return
		}
		if r.URL.Path != "/bot"+testToken+"/sendMessage" {
			t.Errorf("unexpected method path")
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
		}
		if r.FormValue("chat_id") != "-10042" || r.FormValue("message_thread_id") != "7" || r.FormValue("text") != "<b>plain 😀</b>" || r.FormValue("parse_mode") != "" {
			t.Errorf("incorrect text/topic encoding")
		}
		var reply struct {
			MessageID         int  `json:"message_id"`
			AllowWithoutReply bool `json:"allow_sending_without_reply"`
		}
		if json.Unmarshal([]byte(r.FormValue("reply_parameters")), &reply) != nil || reply.MessageID != 5 || !reply.AllowWithoutReply {
			t.Errorf("incorrect mapped reply")
		}
		writeOK(w, `{"message_id":33,"message_thread_id":7,"date":10,"chat":{"id":-10042,"type":"supergroup"},"from":{"id":901,"is_bot":true},"text":"<b>plain 😀</b>"}`)
	}))
	defer srv.Close()
	c, err := New(testConfig(srv.URL), srv.Client(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 {
		t.Fatal("constructor made a network request")
	}
	if err := c.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	reply := domain.MessageRef{Platform: domain.Telegram, Chat: "-10042", Author: "12", ID: "5"}
	result, err := c.SendText(context.Background(), domain.SendTextRequest{TelegramTopic: domain.TopicRef{ChatID: -10042, ThreadID: 7, Generation: 2}, Content: domain.TextContent{Text: "<b>plain 😀</b>", ReplyTo: &reply}})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Parts) != 1 || result.Parts[0].Ref.Author != "901" || result.Parts[0].Ref.ID != "33" || !result.Parts[0].BridgeOwned || result.Parts[0].Capabilities&domain.CanEditText == 0 || result.AcceptedAt.IsZero() {
		t.Fatalf("missing native delivery identity: %#v", result)
	}
	if strings.Contains(fmt.Sprintf("%#v", c), testToken) {
		t.Fatal("client formatting leaked token")
	}
}

func TestSendPhotoUsesSelectedClientAndNativeIdentity(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if initialization(w, r) {
			return
		}
		if r.URL.Path != "/bot"+testToken+"/sendPhoto" {
			t.Errorf("unexpected method path: %s", r.URL.Path)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
		}
		if r.FormValue("chat_id") != "-10042" || r.FormValue("message_thread_id") != "7" || r.FormValue("caption") != "QR Pairing" {
			t.Errorf("incorrect photo parameters")
		}
		file, header, err := r.FormFile("photo")
		if err != nil {
			t.Fatalf("missing photo file: %v", err)
		}
		defer file.Close()
		data, _ := io.ReadAll(file)
		if string(data) != "fake-png-bytes" || header.Filename != "qr.png" {
			t.Errorf("unexpected file content: %s, %s", string(data), header.Filename)
		}
		writeOK(w, `{"message_id":34,"message_thread_id":7,"date":10,"chat":{"id":-10042,"type":"supergroup"},"from":{"id":901,"is_bot":true}}`)
	}))
	defer srv.Close()
	c, err := New(testConfig(srv.URL), srv.Client(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	result, err := c.SendPhoto(context.Background(), domain.SendPhotoRequest{
		TelegramTopic: domain.TopicRef{ChatID: -10042, ThreadID: 7, Generation: 1},
		Caption:       "QR Pairing",
		FileName:      "qr.png",
		Data:          []byte("fake-png-bytes"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Parts) != 1 || result.Parts[0].Ref.Author != "901" || result.Parts[0].Ref.ID != "34" || !result.Parts[0].BridgeOwned {
		t.Fatalf("unexpected delivery result: %#v", result)
	}

	if result.Parts[0].Capabilities&domain.CanPin == 0 {
		t.Fatal("a delivered photo does not advertise CanPin")
	}
}

type partRegistry struct{ part domain.DeliveredPart }

func (p partRegistry) Part(context.Context, domain.MessageRef) (domain.DeliveredPart, error) {
	return p.part, nil
}

func TestMappedLifecycleAndForumsUseActualWireMethods(t *testing.T) {
	calls := make(chan string, 12)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if initialization(w, r) {
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
		}
		method := strings.TrimPrefix(r.URL.Path, "/bot"+testToken+"/")
		calls <- method
		if r.FormValue("chat_id") != "-10042" {
			t.Error("incorrect target chat")
		}
		switch method {
		case "editMessageText":
			if r.FormValue("message_id") != "33" || r.FormValue("text") != "changed" {
				t.Error("incorrect edit")
			}
			writeOK(w, `{"message_id":33,"chat":{"id":-10042},"from":{"id":901,"is_bot":true}}`)
		case "deleteMessage":
			if r.FormValue("message_id") != "33" {
				t.Error("incorrect delete")
			}
			writeOK(w, "true")
		case "setMessageReaction":
			if r.FormValue("message_id") != "33" {
				t.Error("incorrect reaction target")
			}
			if value := r.FormValue("reaction"); value != `[{"type":"emoji","emoji":"👍"}]` && value != "[]" {
				t.Errorf("incorrect reaction: %s", value)
			}
			writeOK(w, "true")
		case "createForumTopic":
			if r.FormValue("name") != "Group" {
				t.Error("incorrect topic name")
			}
			writeOK(w, `{"message_thread_id":9,"name":"Group","icon_color":0}`)
		case "editForumTopic":
			if r.FormValue("message_thread_id") != "9" || r.FormValue("name") != "Renamed" {
				t.Error("incorrect rename")
			}
			writeOK(w, "true")
		default:
			t.Error("unexpected method")
		}
	}))
	defer srv.Close()
	c, err := New(testConfig(srv.URL), srv.Client(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := c.Initialize(ctx); err != nil {
		t.Fatal(err)
	}
	ref := domain.MessageRef{Platform: domain.Telegram, Chat: "-10042", Author: "901", ID: "33"}
	c.BindParts(partRegistry{domain.DeliveredPart{Ref: ref, Role: domain.RolePrimary, BridgeOwned: true, Capabilities: domain.CanEditText | domain.CanDelete | domain.CanReact}})
	if err := c.EditText(ctx, ref, domain.TextContent{Text: "changed"}); err != nil {
		t.Fatal(err)
	}
	if err := c.SetOwnReaction(ctx, ref, "👍"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetOwnReaction(ctx, ref, ""); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
	topic, err := c.CreateTopic(ctx, -10042, "Group")
	if err != nil || topic.ChatID != -10042 || topic.ThreadID != 9 || topic.Generation != 0 {
		t.Fatalf("topic result = %#v, %v", topic, err)
	}
	if err := c.RenameTopic(ctx, topic, "Renamed"); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 6 {
		t.Fatalf("wire calls = %d", len(calls))
	}
	ref.Author = "12"
	if err := c.EditText(ctx, ref, domain.TextContent{Text: "not owned"}); err == nil {
		t.Fatal("edited user message")
	}
	if len(calls) != 6 {
		t.Fatal("unauthorized edit reached wire")
	}
}

func TestSendTextTransfersEntities(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if initialization(w, r) {
			return
		}
		if r.URL.Path != "/bot"+testToken+"/sendMessage" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
		}
		entitiesRaw := r.FormValue("entities")
		if entitiesRaw == "" {
			t.Fatalf("expected entities in form value")
		}
		var entities []struct {
			Type   string `json:"type"`
			Offset int    `json:"offset"`
			Length int    `json:"length"`
			URL    string `json:"url"`
		}
		if err := json.Unmarshal([]byte(entitiesRaw), &entities); err != nil {
			t.Fatalf("failed to unmarshal entities: %v", err)
		}
		if len(entities) != 1 || entities[0].Type != "text_link" || entities[0].URL != "https://example.com" {
			t.Fatalf("unexpected entities: %+v", entities)
		}
		writeOK(w, `{"message_id":34,"message_thread_id":7,"date":10,"chat":{"id":-10042,"type":"supergroup"},"from":{"id":901,"is_bot":true},"text":"link"}`)
	}))
	defer srv.Close()

	c, err := New(testConfig(srv.URL), srv.Client(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}

	req := domain.SendTextRequest{
		TelegramTopic: domain.TopicRef{ChatID: -10042, ThreadID: 7, Generation: 1},
		Content: domain.TextContent{
			Text: "link",
			Entities: []domain.TextEntity{
				{Kind: "text_link", StartUTF16: 0, LengthUTF16: 4, URL: "https://example.com"},
			},
		},
	}
	res, err := c.SendText(context.Background(), req)
	if err != nil {
		t.Fatalf("SendText failed: %v", err)
	}
	if len(res.Parts) != 1 || res.Parts[0].Ref.ID != "34" {
		t.Fatalf("unexpected send result: %+v", res)
	}
}

func TestSendMediaReply(t *testing.T) {
	var wantReply bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if initialization(w, r) {
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
		}
		method := strings.TrimPrefix(r.URL.Path, "/bot"+testToken+"/")
		if method != "sendPhoto" && method != "sendSticker" && r.FormValue("caption") != "caption" {
			t.Errorf("incorrect caption for %s", method)
		}
		var reply struct {
			MessageID         int  `json:"message_id"`
			AllowWithoutReply bool `json:"allow_sending_without_reply"`
		}
		value := r.FormValue("reply_parameters")
		if wantReply && (json.Unmarshal([]byte(value), &reply) != nil || reply.MessageID != 5 || !reply.AllowWithoutReply) {
			t.Errorf("incorrect reply parameters: %q", value)
		} else if !wantReply && value != "" {
			t.Errorf("unexpected reply parameters: %q", value)
		}
		writeOK(w, `{"message_id":34,"message_thread_id":7,"date":10,"chat":{"id":-10042,"type":"supergroup"},"from":{"id":901,"is_bot":true}}`)
	}))
	defer srv.Close()
	c, err := New(testConfig(srv.URL), srv.Client(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	topic := domain.TopicRef{ChatID: -10042, ThreadID: 7, Generation: 1}
	reply := domain.MessageRef{Platform: domain.Telegram, Chat: "-10042", Author: "12", ID: "5"}
	wantReply = true
	if _, err := c.SendPhoto(context.Background(), domain.SendPhotoRequest{TelegramTopic: topic, Data: []byte("photo"), ReplyTo: &reply}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []domain.MediaKind{domain.MediaVideo, domain.MediaAnimation, domain.MediaVoice, domain.MediaAudio, domain.MediaSticker, domain.MediaDocument} {
		t.Run(string(kind), func(t *testing.T) {
			if _, err := c.SendMedia(context.Background(), domain.SendMediaRequest{TelegramTopic: topic, Media: domain.MediaRef{Kind: kind, Caption: "caption"}, Data: []byte("media"), ReplyTo: &reply}); err != nil {
				t.Fatal(err)
			}
		})
	}
	wantReply = false
	if _, err := c.SendPhoto(context.Background(), domain.SendPhotoRequest{TelegramTopic: topic, Data: []byte("photo")}); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []domain.MessageRef{
		{Platform: domain.Telegram, Chat: "-10043", Author: "12", ID: "5"},
		{Platform: domain.Telegram, Chat: "-10042", Author: "12", ID: "05"},
		{Platform: domain.WhatsApp, Chat: "-10042", Author: "12", ID: "5"},
	} {
		if _, err := c.SendPhoto(context.Background(), domain.SendPhotoRequest{TelegramTopic: topic, Data: []byte("photo"), ReplyTo: &invalid}); err == nil {
			t.Error("accepted invalid photo reply")
		}
		if _, err := c.SendMedia(context.Background(), domain.SendMediaRequest{TelegramTopic: topic, Media: domain.MediaRef{Kind: domain.MediaVideo}, Data: []byte("media"), ReplyTo: &invalid}); err == nil {
			t.Error("accepted invalid media reply")
		}
	}
}

var _ io.Reader

func TestSendMediaGroup(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kinds []domain.MediaKind
	}{
		{"photo_video", []domain.MediaKind{domain.MediaPhoto, domain.MediaVideo}},
		{"ten_photos", []domain.MediaKind{domain.MediaPhoto, domain.MediaPhoto, domain.MediaPhoto, domain.MediaPhoto, domain.MediaPhoto, domain.MediaPhoto, domain.MediaPhoto, domain.MediaPhoto, domain.MediaPhoto, domain.MediaPhoto}},
		{"audio", []domain.MediaKind{domain.MediaAudio, domain.MediaAudio}},
		{"documents", []domain.MediaKind{domain.MediaDocument, domain.MediaDocument}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := make([]domain.SendMediaGroupItem, len(tc.kinds))
			for i, kind := range tc.kinds {
				items[i] = domain.SendMediaGroupItem{MemberID: fmt.Sprint(i), Media: domain.MediaRef{Kind: kind, Caption: fmt.Sprintf("caption%d", i), FileName: "original.jpg"}, Entities: []domain.TextEntity{{Kind: "bold", StartUTF16: 0, LengthUTF16: 1}}, Data: []byte(fmt.Sprintf("data%d", i)), ReplyTo: &domain.MessageRef{Platform: domain.Telegram, Chat: "-10042", Author: "12", ID: "5"}}
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if initialization(w, r) {
					return
				}
				if r.URL.Path != "/bot"+testToken+"/sendMediaGroup" {
					t.Errorf("unexpected path: %s", r.URL.Path)
					return
				}
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					t.Error(err)
					return
				}
				if r.FormValue("chat_id") != "-10042" || r.FormValue("message_thread_id") != "7" {
					t.Error("incorrect topic")
				}
				var reply struct {
					MessageID         int  `json:"message_id"`
					AllowWithoutReply bool `json:"allow_sending_without_reply"`
				}
				if json.Unmarshal([]byte(r.FormValue("reply_parameters")), &reply) != nil || reply.MessageID != 5 || !reply.AllowWithoutReply {
					t.Error("incorrect reply")
				}
				var media []struct {
					Type     string `json:"type"`
					Media    string `json:"media"`
					Caption  string `json:"caption"`
					Entities []struct {
						Type string `json:"type"`
					} `json:"caption_entities"`
				}
				if err := json.Unmarshal([]byte(r.FormValue("media")), &media); err != nil || len(media) != len(items) {
					t.Errorf("invalid media: %v", err)
					return
				}
				var result []string
				for i, m := range media {
					if m.Type != string(tc.kinds[i]) || m.Caption != items[i].Media.Caption || len(m.Entities) != 1 || m.Entities[0].Type != "bold" || !strings.HasSuffix(m.Media, "-original.jpg") {
						t.Errorf("incorrect item %d", i)
					}
					file, _, err := r.FormFile(strings.TrimPrefix(m.Media, "attach://"))
					if err != nil {
						t.Error(err)
						return
					}
					data, err := io.ReadAll(file)
					file.Close()
					if err != nil || string(data) != string(items[i].Data) {
						t.Errorf("incorrect attachment %d", i)
					}
					result = append(result, fmt.Sprintf(`{"message_id":%d,"message_thread_id":7,"chat":{"id":-10042},"from":{"id":901}}`, 100+i))
				}
				writeOK(w, "["+strings.Join(result, ",")+"]")
			}))
			defer srv.Close()
			c, err := New(testConfig(srv.URL), srv.Client(), nil)
			if err != nil {
				t.Fatal(err)
			}
			result, err := c.SendMediaGroup(context.Background(), domain.SendMediaGroupRequest{TelegramTopic: domain.TopicRef{ChatID: -10042, ThreadID: 7}, Items: items})
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Parts) != len(items) || result.AcceptedAt.IsZero() {
				t.Fatalf("invalid result: %#v", result)
			}
			for i, part := range result.Parts {
				if part.MemberID != items[i].MemberID || part.Part.Ref.ID != fmt.Sprint(100+i) {
					t.Errorf("incorrect mapping: %#v", part)
				}
			}
		})
	}
}

func TestSendMediaGroupRejectsInvalidInput(t *testing.T) {
	base := domain.SendMediaGroupItem{MemberID: "a", Media: domain.MediaRef{Kind: domain.MediaPhoto}, Data: []byte("x")}
	other := base
	other.MemberID = "b"
	badKind := other
	badKind.Media.Kind = domain.MediaAudio
	reply := other
	reply.ReplyTo = &domain.MessageRef{Platform: domain.Telegram, Chat: "-10042", Author: "12", ID: "5"}
	many := make([]domain.SendMediaGroupItem, 11)
	for i := range many {
		many[i] = base
		many[i].MemberID = fmt.Sprint(i)
	}
	for _, items := range [][]domain.SendMediaGroupItem{{base}, many, {base, badKind}, {base, reply}, {base, base}} {
		c, err := New(testConfig("http://localhost"), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.SendMediaGroup(context.Background(), domain.SendMediaGroupRequest{TelegramTopic: domain.TopicRef{ChatID: -10042}, Items: items})
		var ae domain.AdapterError
		if !errors.As(err, &ae) || ae.Class != domain.Permanent {
			t.Errorf("expected permanent error, got %v", err)
		}
	}
}

func TestSendMediaGroupUncertainResponse(t *testing.T) {
	for _, response := range []string{
		`[]`,
		`[{"message_id":0,"chat":{"id":-10042},"from":{"id":901}},{"message_id":2,"chat":{"id":-10042},"from":{"id":901}}]`,
		`[{"message_id":2,"chat":{"id":-10042},"from":{"id":901}},{"message_id":2,"chat":{"id":-10042},"from":{"id":901}}]`,
		`[{"message_id":2,"chat":{"id":-10042},"from":{"id":901}}]`,
		`[{"message_id":"bad"}]`,
		`[{"message_id":2,"chat":{"id":-10042}},{"message_id":3,"chat":{"id":-10042},"from":{"id":901}}]`,
	} {
		t.Run(response, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !initialization(w, r) {
					writeOK(w, response)
				}
			}))
			defer srv.Close()
			c, err := New(testConfig(srv.URL), srv.Client(), nil)
			if err != nil {
				t.Fatal(err)
			}
			items := []domain.SendMediaGroupItem{{MemberID: "a", Media: domain.MediaRef{Kind: domain.MediaPhoto}, Data: []byte("a")}, {MemberID: "b", Media: domain.MediaRef{Kind: domain.MediaPhoto}, Data: []byte("b")}}
			result, err := c.SendMediaGroup(context.Background(), domain.SendMediaGroupRequest{TelegramTopic: domain.TopicRef{ChatID: -10042}, Items: items})
			var ae domain.AdapterError
			if !errors.As(err, &ae) || ae.Class != domain.Uncertain || !ae.MayHaveApplied || len(result.Parts) != 0 {
				t.Errorf("expected uncertain without mappings, got %#v %v", result, err)
			}
		})
	}
}

func TestSendMediaGroupOverBudgetIsSplittable(t *testing.T) {
	data := make([]byte, maxUploadBytes/2+1)
	items := []domain.SendMediaGroupItem{
		{MemberID: "a", Media: domain.MediaRef{Kind: domain.MediaDocument}, Data: data},
		{MemberID: "b", Media: domain.MediaRef{Kind: domain.MediaDocument}, Data: data},
	}
	c, err := New(testConfig("http://localhost"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	request := domain.SendMediaGroupRequest{TelegramTopic: domain.TopicRef{ChatID: -10042}, Items: items}
	_, err = c.SendMediaGroup(context.Background(), request)
	var ae domain.AdapterError
	if !errors.As(err, &ae) || ae.Class != domain.Transient || ae.Code != "media_group_too_large" || ae.MayHaveApplied {
		t.Fatalf("expected splittable pre-send error, got %v", err)
	}
	items[0].Data = make([]byte, maxUploadBytes+1)
	items[1].Data = []byte("x")
	_, err = c.SendMediaGroup(context.Background(), request)
	if !errors.As(err, &ae) || ae.Class != domain.Permanent {
		t.Fatalf("expected invalid member to remain permanent, got %v", err)
	}
}

func TestSendMediaGroupQueuedUploadRespectsRateLimit(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	secondSent := make(chan struct{}, 1)
	secondRights := make(chan struct{})
	var uploads, rights atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if initialization(w, r) {
			if r.URL.Path == "/bot"+testToken+"/getChatMember" && rights.Add(1) == 3 {
				close(secondRights)
			}
			return
		}
		if uploads.Add(1) == 1 {
			close(started)
			<-release
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":30}}`)
			return
		}
		secondSent <- struct{}{}
		writeOK(w, `[{"message_id":1,"chat":{"id":-10042},"from":{"id":901}},{"message_id":2,"chat":{"id":-10042},"from":{"id":901}}]`)
	}))
	defer srv.Close()
	c, err := New(testConfig(srv.URL), srv.Client(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.SetLimiterIntervals(0, 0)
	request := domain.SendMediaGroupRequest{TelegramTopic: domain.TopicRef{ChatID: -10042}, Items: []domain.SendMediaGroupItem{
		{MemberID: "a", Media: domain.MediaRef{Kind: domain.MediaDocument}, Data: []byte("a")},
		{MemberID: "b", Media: domain.MediaRef{Kind: domain.MediaDocument}, Data: []byte("b")},
	}}
	firstDone := make(chan error, 1)
	go func() { _, err := c.SendMediaGroup(context.Background(), request); firstDone <- err }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("first upload did not start")
	}
	c.limiter.mu.Lock()
	firstWait := c.limiter.lastChatSend
	c.limiter.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	secondDone := make(chan error, 1)
	go func() { _, err := c.SendMediaGroup(ctx, request); secondDone <- err }()
	select {
	case <-secondRights:
	case <-time.After(5 * time.Second):
		close(release)
		<-firstDone
		t.Fatal("second upload did not reach rights check")
	}
	deadline := time.Now().Add(250 * time.Millisecond)
	for time.Now().Before(deadline) {
		c.limiter.mu.Lock()
		passed := c.limiter.lastChatSend.After(firstWait)
		c.limiter.mu.Unlock()
		if passed {
			break
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	if err := <-firstDone; err == nil {
		t.Fatal("first upload did not return the rate limit error")
	}
	select {
	case <-secondSent:
		cancel()
		<-secondDone
		t.Fatal("queued upload sent during rate limit backoff")
	case <-time.After(200 * time.Millisecond):
	}
	cancel()
	if err := <-secondDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("queued upload did not stop on cancellation: %v", err)
	}
}

func TestSendMediaGroupSerializesUploadsAcrossClients(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var uploads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if initialization(w, r) {
			return
		}
		if uploads.Add(1) == 1 {
			started <- struct{}{}
			<-release
		}
		writeOK(w, `[{"message_id":1,"chat":{"id":-10042},"from":{"id":901}},{"message_id":2,"chat":{"id":-10042},"from":{"id":901}}]`)
	}))
	defer srv.Close()
	first, err := New(testConfig(srv.URL), srv.Client(), nil)
	if err != nil {
		t.Fatal(err)
	}
	second, err := New(testConfig(srv.URL), srv.Client(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*Client{first, second} {
		if err := c.Initialize(context.Background()); err != nil {
			t.Fatal(err)
		}
		c.SetLimiterIntervals(0, 0)
	}
	request := domain.SendMediaGroupRequest{TelegramTopic: domain.TopicRef{ChatID: -10042}, Items: []domain.SendMediaGroupItem{
		{MemberID: "a", Media: domain.MediaRef{Kind: domain.MediaDocument}, Data: []byte("a")},
		{MemberID: "b", Media: domain.MediaRef{Kind: domain.MediaDocument}, Data: []byte("b")},
	}}
	done := make(chan error, 1)
	go func() { _, err := first.SendMediaGroup(context.Background(), request); done <- err }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("first upload did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err = second.SendMediaGroup(ctx, request)
	close(release)
	if firstErr := <-done; firstErr != nil {
		t.Fatal(firstErr)
	}
	if !errors.Is(err, context.DeadlineExceeded) || uploads.Load() != 1 {
		t.Fatalf("waiting upload was not canceled before sending: err=%v uploads=%d", err, uploads.Load())
	}
	if _, err := second.SendMediaGroup(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if uploads.Load() != 2 {
		t.Fatalf("uploads after release = %d", uploads.Load())
	}
}
