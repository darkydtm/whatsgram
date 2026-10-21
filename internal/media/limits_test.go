package media

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A media duration is attacker-controlled. Without an output cap, a voice note
// claiming hours of audio keeps a worker busy for that whole time: the process
// timeout is per job, not per second of input.
func TestFFmpegCapsOutputDuration(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	script := filepath.Join(dir, "fake-ffmpeg")
	// Record the arguments so the test can assert on them without running ffmpeg.
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + log + "\nexit 0\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}

	f := NewFFmpeg(script, time.Minute)
	f.MaxDuration = 90 * time.Second
	if err := f.ConvertAudioToTelegramVoice(context.Background(), "in.ogg", "out.ogg"); err != nil {
		t.Fatalf("convert: %v", err)
	}

	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(raw)), "\n")
	capped := false
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-t" && args[i+1] == "90.000" {
			capped = true
		}
	}
	if !capped {
		t.Fatalf("duration cap missing from ffmpeg args: %v", args)
	}
	// The cap must precede the destination, otherwise ffmpeg reads it as an input
	// option and the output stays unbounded.
	if args[len(args)-1] != "out.ogg" {
		t.Fatalf("destination is not last: %v", args)
	}
}

// Workers bounds concurrent conversions. The configured value used to be validated
// and then ignored, so every delivery could start its own transcode.
func TestWorkersBoundConcurrentConversions(t *testing.T) {
	pipe, err := NewPipeline(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	pipe.WithWorkers(1)

	release, err := pipe.acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	blocked := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_, err := pipe.acquire(ctx)
		blocked <- err
	}()
	select {
	case err := <-blocked:
		if err == nil {
			t.Fatal("a second conversion started while the only slot was held")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("acquire did not respect the deadline")
	}

	release()
	second, err := pipe.acquire(context.Background())
	if err != nil {
		t.Fatalf("slot not released: %v", err)
	}
	second()
}
