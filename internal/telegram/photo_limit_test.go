package telegram

import (
	"context"
	"testing"

	"github.com/darkydtm/whatsgram/internal/domain"
)

// sendPhoto is capped at 10 MB while a general upload is capped at 50 MB. Accepting
// the larger limit locally meant a 20 MB image passed validation, cost a full
// upload, and was then refused by Telegram as a permanent error.
func TestSendPhotoRejectsAboveThePhotoLimit(t *testing.T) {
	c, err := New(testConfig("http://127.0.0.1:1"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.ready = true

	_, err = c.SendPhoto(context.Background(), domain.SendPhotoRequest{
		TelegramTopic: domain.TopicRef{ChatID: c.cfg.ChatID, ThreadID: 7, Generation: 1},
		Data:          make([]byte, maxPhotoBytes+1),
	})
	if err == nil {
		t.Fatal("an oversized photo was accepted")
	}
	if maxPhotoBytes != 10*1024*1024 {
		t.Fatalf("photo limit drifted from the documented 10 MB: %d", maxPhotoBytes)
	}
}

// A body below the limit must still be rejected only by the network, not by the
// size gate, so the gate above is not passing everything by accident.
func TestSendPhotoAcceptsBelowThePhotoLimit(t *testing.T) {
	c, err := New(testConfig("http://127.0.0.1:1"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.ready = true

	_, err = c.SendPhoto(context.Background(), domain.SendPhotoRequest{
		TelegramTopic: domain.TopicRef{ChatID: c.cfg.ChatID, ThreadID: 7, Generation: 1},
		Data:          make([]byte, 1024),
	})
	if err == nil {
		t.Fatal("expected a network error against an unreachable endpoint")
	}
	if adapterErr, ok := err.(domain.AdapterError); ok && adapterErr.Code == "invalid_target" {
		t.Fatal("a small photo was refused by the size gate")
	}
}
