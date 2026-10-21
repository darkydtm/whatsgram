package telegram

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/darkydtm/whatsgram/internal/domain"
)

// A private reply exists so a credential never lands in the shared forum. The
// adapter must honour the requested chat: sending to the configured forum while
// believing it answered a DM is exactly the leak this guards against.
func TestSendTextHonoursRequestedChatID(t *testing.T) {
	for _, tc := range []struct {
		name    string
		chatID  int64
		thread  int64
		allowed bool
	}{
		{name: "allowed user dm", chatID: 12, thread: 0, allowed: true},
		{name: "forum", chatID: -10042, thread: 7, allowed: true},
		{name: "stranger dm", chatID: 999, thread: 0, allowed: false},
		{name: "forum thread on a dm", chatID: 12, thread: 3, allowed: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotChat, gotThread string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if initialization(w, r) {
					return
				}
				if r.URL.Path != "/bot"+testToken+"/sendMessage" {
					t.Errorf("unexpected path %s", r.URL.Path)
					return
				}
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					t.Error(err)
					return
				}
				gotChat, gotThread = r.FormValue("chat_id"), r.FormValue("message_thread_id")
				writeOK(w, `{"message_id":44,"message_thread_id":`+nonEmptyOrZero(gotThread)+`,"date":10,"chat":{"id":`+gotChat+`,"type":"private"},"from":{"id":901,"is_bot":true},"text":"secret"}`)
			}))
			defer srv.Close()

			c, err := New(testConfig(srv.URL), srv.Client(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Initialize(context.Background()); err != nil {
				t.Fatalf("initialize: %v", err)
			}
			_, sendErr := c.SendText(context.Background(), domain.SendTextRequest{
				OperationKey:  "reply-private:1",
				TelegramTopic: domain.TopicRef{ChatID: tc.chatID, ThreadID: tc.thread},
				Content:       domain.TextContent{Text: "secret"},
			})

			if !tc.allowed {
				if sendErr == nil {
					t.Fatalf("sending to chat %d thread %d must be refused", tc.chatID, tc.thread)
				}
				if gotChat != "" {
					t.Fatalf("a refused send still reached the wire for chat %s", gotChat)
				}
				return
			}
			if sendErr != nil {
				t.Fatalf("send: %v", sendErr)
			}
			if gotChat == "" {
				t.Fatal("nothing reached the wire")
			}
			wantChat := tc.chatID
			if gotChat != strconv.FormatInt(wantChat, 10) {
				t.Fatalf("message delivered to chat %s, want %d - a private reply leaked into another chat", gotChat, wantChat)
			}
		})
	}
}

func nonEmptyOrZero(s string) string {
	if s == "" {
		return "0"
	}
	return s
}
