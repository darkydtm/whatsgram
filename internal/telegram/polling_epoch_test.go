package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/darkydtm/whatsgram/internal/domain"
	"github.com/darkydtm/whatsgram/internal/store"
)

func TestPollingRateLimitCancellationCapsAndEpochDiagnostic(t *testing.T) {
	cases := []struct {
		name, result string
		offset       int64
		wantOffset   int64
		old          bool
		class        domain.ErrorClass
		// keepsPolling marks a response the loop recovers from instead of failing.
		keepsPolling bool
	}{
		{name: "rate_limit", result: `{"ok":false,"error_code":429,"description":"` + testToken + `","parameters":{"retry_after":2}}`, class: ""},
		// No update id at all: the offset cannot advance, so this really is fatal.
		{name: "unidentifiable", result: `{"ok":true,"result":[{"message":{}}]}`, class: domain.Permanent},
		// A single unparseable update must be quarantined, not wedge ingestion.
		{name: "oversize_update", result: `{"ok":true,"result":[{"update_id":1,"future":"` + strings.Repeat("x", MaxUpdateBytes) + `"}]}`, wantOffset: 2, keepsPolling: true},
		{name: "batch_limit", result: `{"ok":true,"result":[` + strings.TrimSuffix(strings.Repeat(`{"update_id":1},`, 101), ",") + `]}`, class: domain.Permanent},
		// A replayed update below the stored offset is skipped, not a fatal error.
		{name: "lower_epoch", result: `{"ok":true,"result":[{"update_id":1}]}`, offset: 43, wantOffset: 43, keepsPolling: true},
		// A cursor older than the Bot API retention window is rewound, not fatal.
		{name: "idle_epoch", result: `{"ok":true,"result":[]}`, offset: 43, wantOffset: 0, old: true, keepsPolling: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "db"), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := db.AcceptTelegramBatch(context.Background(), nil, tc.offset, "epoch"); err != nil {
				t.Fatal(err)
			}
			var count atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if initialization(w, r) {
					return
				}
				count.Add(1)
				fmt.Fprint(w, tc.result)
			}))
			defer srv.Close()
			c, err := New(testConfig(srv.URL), srv.Client(), nil)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			options := PollOptions{LastContact: time.Now()}
			if tc.old {
				options.LastContact = time.Now().Add(-8 * 24 * time.Hour)
			}
			err = c.RunPolling(ctx, db, options)

			switch {
			case tc.name == "rate_limit":
				if !errors.Is(err, context.DeadlineExceeded) || count.Load() != 1 {
					t.Fatal("429 delay/cancellation violated")
				}
				time.Sleep(50 * time.Millisecond)
				if count.Load() != 1 {
					t.Fatal("polling continued after return")
				}
			case tc.keepsPolling:
				if errors.Is(err, ErrEpochReviewRequired) {
					t.Fatalf("%s must not terminate the bridge: %v", tc.name, err)
				}
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("%s should keep polling until cancelled, got %v", tc.name, err)
				}
				if tc.old && count.Load() == 0 {
					t.Fatal("a rewound cursor must still poll the API")
				}
			default:
				var classified domain.AdapterError
				if !errors.As(err, &classified) || classified.Class != tc.class || count.Load() != 1 {
					t.Fatalf("caps/error = %v", err)
				}
			}

			cursor, err := db.Cursor(context.Background(), "telegram")
			if err != nil || cursor.NextOffset != tc.wantOffset || cursor.Epoch != "epoch" {
				t.Fatalf("cursor = %d/%q, want %d/epoch", cursor.NextOffset, cursor.Epoch, tc.wantOffset)
			}
			if tc.name == "oversize_update" {
				// The rejected update is admitted as a quarantined placeholder so the
				// offset can move past it; dropping it would block every later update.
				var admitted int
				if err := db.DB().QueryRowContext(context.Background(), "SELECT COUNT(*) FROM bridge_inbox").Scan(&admitted); err != nil {
					t.Fatal(err)
				}
				if admitted == 0 {
					t.Fatal("an unparseable update must be admitted as a placeholder, not dropped")
				}
			}
		})
	}
}

// A transient store failure while admitting a batch is backpressure, not a reason
// to stop polling: the old code ended the loop and left the bridge deaf until a
// manual restart.
func TestPollingRetriesTransientAdmissionFailure(t *testing.T) {
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "db"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.AcceptTelegramBatch(context.Background(), nil, 0, "epoch"); err != nil {
		t.Fatal(err)
	}
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if initialization(w, r) {
			return
		}
		count.Add(1)
		// A real update is required: an empty batch never reaches the store.
		fmt.Fprint(w, `{"ok":true,"result":[{"update_id":1,"message":{"message_id":1,"date":1700000000,"from":{"id":42},"chat":{"id":-10042},"text":"hello"}}]}`)
	}))
	defer srv.Close()
	c, err := New(testConfig(srv.URL), srv.Client(), nil)
	if err != nil {
		t.Fatal(err)
	}
	flaky := &flakyBatchStore{Store: db}
	flaky.failRemaining.Store(2)
	// Long enough for at least two backoff rounds: the first retry waits 250ms.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = c.RunPolling(ctx, flaky, PollOptions{LastContact: time.Now()})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a transient admission failure must be retried, got %v", err)
	}
	if flaky.attempts.Load() < 2 {
		t.Fatalf("admission attempted only %d times, expected retries", flaky.attempts.Load())
	}
}

type flakyBatchStore struct {
	*store.Store
	failRemaining atomic.Int32
	attempts      atomic.Int32
}

func (f *flakyBatchStore) AcceptTelegramBatch(ctx context.Context, events []domain.Event, next int64, epoch string) error {
	f.attempts.Add(1)
	if f.failRemaining.Add(-1) >= 0 {
		return store.ErrBusy
	}
	return f.Store.AcceptTelegramBatch(ctx, events, next, epoch)
}

// A rejected update must still advance the offset, otherwise one malformed payload
// blocks every later update forever.
func TestQuarantineFallbackKeepsUpdateID(t *testing.T) {
	raw := json.RawMessage(`{"update_id":42,"message":{"message_id":1}}`)
	e := NormalizeFallback(testConfig("https://example.test"), raw, "epoch", "invalid_payload")
	if e.Key != "42" {
		t.Fatalf("fallback key = %q, want the update id", e.Key)
	}
	if e.Kind != domain.KindUnsupported || !e.Kind.Known() {
		t.Fatalf("fallback kind = %q, must be a claimable quarantined kind", e.Kind)
	}
	if len(e.Raw) != 0 {
		t.Fatal("a rejected payload must not be retained raw")
	}
}
