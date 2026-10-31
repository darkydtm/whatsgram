package coordinator

import (
	"context"
	"testing"

	"github.com/darkydtm/whatsgram/internal/admin"
)

func TestOnlyTheDriverCanPair(t *testing.T) {
	coord, _, _, _, pairing := setupTestEnvironment(t)
	ctx := context.Background()

	executor := &AdminExecutor{coord: coord}
	in := admin.Input{Source: admin.Telegram, ChatID: coord.cfg.Telegram.ChatID, UserID: 43, HasUser: true, ThreadID: 12}
	cmd := admin.ParsedCommand{Name: "pair", Mode: "qr"}

	if err := executor.handlePair(ctx, cmd, in); err != nil {
		t.Fatalf("handlePair: %v", err)
	}
	if pairing.qrCalls != 0 {
		t.Fatalf("pairing started for a non-driver: %d calls", pairing.qrCalls)
	}

	in.UserID = 42
	if err := executor.handlePair(ctx, cmd, in); err != nil {
		t.Fatalf("handlePair as driver: %v", err)
	}
	if pairing.qrCalls != 1 {
		t.Fatalf("driver could not pair: %d calls", pairing.qrCalls)
	}
}
