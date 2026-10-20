package telegram

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/darkydtm/whatsgram/internal/domain"
)

// A single transient failure during the handshake used to latch the client
// offline for the lifetime of the process: Initialize cleared ready at entry and
// every later call bailed out in identity() before it could retry. One 429 then
// stopped all outbound Telegram traffic, which is one of the production
// symptoms. The client must recover on its own once the API answers again.
func TestTransientHandshakeFailureDoesNotLatchClientOffline(t *testing.T) {
	var failing atomic.Bool
	failing.Store(true)
	var sent atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "getChatMember") && failing.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests"}`))
			return
		}
		if initialization(w, r) {
			return
		}
		sent.Add(1)
		writeOK(w, `{"message_id":501,"date":1700000000,"chat":{"id":-10042,"type":"supergroup"},"from":{"id":901,"is_bot":true},"text":"text","message_thread_id":7}`)
	}))
	defer srv.Close()

	c, err := New(testConfig(srv.URL), srv.Client(), nil)
	if err != nil {
		t.Fatal(err)
	}
	request := domain.SendTextRequest{TelegramTopic: domain.TopicRef{ChatID: -10042, ThreadID: 7}, Content: domain.TextContent{Text: "text"}}

	if _, err := c.SendText(context.Background(), request); err == nil {
		t.Fatal("a revoked handshake must not silently report success")
	}
	if sent.Load() != 0 {
		t.Fatal("no message may reach the wire while the handshake fails")
	}

	failing.Store(false)
	result, err := c.SendText(context.Background(), request)
	if err != nil {
		t.Fatalf("client did not recover after the transient failure: %v", err)
	}
	if len(result.Parts) != 1 || result.Parts[0].Ref.ID != "501" {
		t.Fatalf("recovered send produced %#v", result.Parts)
	}
	if sent.Load() != 1 {
		t.Fatalf("expected exactly one wire send after recovery, got %d", sent.Load())
	}
}

// The handshake must not re-fetch the immutable identity on every send: that
// tripled the API calls per message and widened the window where one failure
// disabled the client.
func TestRepeatedSendsDoNotRefetchIdentity(t *testing.T) {
	var getMe atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "getMe") {
			getMe.Add(1)
		}
		if initialization(w, r) {
			return
		}
		writeOK(w, `{"message_id":601,"date":1700000000,"chat":{"id":-10042,"type":"supergroup"},"from":{"id":901,"is_bot":true},"text":"text","message_thread_id":7}`)
	}))
	defer srv.Close()

	c, err := New(testConfig(srv.URL), srv.Client(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	request := domain.SendTextRequest{TelegramTopic: domain.TopicRef{ChatID: -10042, ThreadID: 7}, Content: domain.TextContent{Text: "text"}}
	for i := 0; i < 5; i++ {
		if _, err := c.SendText(context.Background(), request); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if got := getMe.Load(); got != 1 {
		t.Fatalf("getMe called %d times for one handshake and five sends, want 1", got)
	}
}
