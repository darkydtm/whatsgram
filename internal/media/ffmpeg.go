package media

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// FFmpeg wraps external ffmpeg binary execution with safety and resource limits.
type FFmpeg struct {
	Path    string
	Timeout time.Duration
	// MaxDuration caps the length of what is written out. A voice note claiming a
	// ten-hour duration is a hostile input: ffmpeg would spend that whole time
	// encoding before the process timeout ever fired.
	MaxDuration time.Duration
}

// NewFFmpeg creates an FFmpeg instance.
func NewFFmpeg(path string, timeout time.Duration) *FFmpeg {
	if path == "" {
		if p, err := exec.LookPath("ffmpeg"); err == nil {
			path = p
		} else {
			path = "ffmpeg"
		}
	}
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	return &FFmpeg{
		Path:    path,
		Timeout: timeout,
	}
}

// run executes ffmpeg command with args using direct exec.CommandContext (no shell interpolation).
// Every caller passes the destination path last, so the duration cap is inserted
// there as an output option.
func (f *FFmpeg) run(ctx context.Context, args ...string) error {
	runCtx, cancel := context.WithTimeout(ctx, f.Timeout)
	defer cancel()

	if f.MaxDuration > 0 && len(args) >= 2 {
		capped := make([]string, 0, len(args)+2)
		capped = append(capped, args[:len(args)-1]...)
		capped = append(capped, "-t", strconv.FormatFloat(f.MaxDuration.Seconds(), 'f', 3, 64), args[len(args)-1])
		args = capped
	}

	cmd := exec.CommandContext(runCtx, f.Path, args...)
	// ffmpeg writes progress to stderr even on success, so only keep the tail: the
	// cause of a failure is in the last lines, and an unbounded buffer on a long
	// conversion would grow without limit.
	var stderr tailBuffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if runCtx.Err() == context.DeadlineExceeded {
			return &ConversionError{Reason: "ffmpeg timed out after " + f.Timeout.String(), Err: ErrConversionFailed, Transient: true}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// A missing binary is a configuration fault, not a bad input: saying so
		// saves the operator from hunting a corrupt file that is actually fine.
		if errors.Is(err, exec.ErrNotFound) {
			return &ConversionError{Reason: "ffmpeg is not installed or not on PATH", Err: ErrFFmpegUnavailable}
		}
		detail := stderr.String()
		if detail == "" {
			detail = err.Error()
		}
		// A corrupt or unsupported input fails the same way every time; a full disk
		// or a dead encoder does not, and dead-lettering those loses the message.
		transient := strings.Contains(detail, "No space left on device") || strings.Contains(detail, "Resource temporarily unavailable")
		return &ConversionError{Reason: detail, Err: ErrConversionFailed, Transient: transient}
	}
	return nil
}

// tailBuffer keeps the last few KiB written to it. ffmpeg reports the actual cause
// on the final lines, and a conversion of a long recording would otherwise
// accumulate the entire progress log in memory.
type tailBuffer struct {
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > 4096 {
		t.buf = t.buf[len(t.buf)-4096:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	return strings.TrimSpace(string(t.buf))
}

// ConversionError carries why a conversion failed. Every failure used to collapse
// into the same "exit error", which left the operator unable to tell a missing
// binary from a corrupt file.
type ConversionError struct {
	Reason string
	Err    error
	// Transient marks a failure worth retrying: a timeout or a full disk will
	// resolve, a codec that cannot handle the input will not.
	Transient bool
}

func (e *ConversionError) Error() string {
	if e.Reason == "" {
		return e.Err.Error()
	}
	return e.Err.Error() + ": " + e.Reason
}

func (e *ConversionError) Unwrap() error { return e.Err }

// ConvertAudioToTelegramVoice converts input audio into Telegram voice message format (OGG Opus).
func (f *FFmpeg) ConvertAudioToTelegramVoice(ctx context.Context, src, dst string) error {
	args := []string{"-y", "-i", src, "-c:a", "libopus", "-b:a", "32k", "-vbr", "on", dst}
	return f.run(ctx, args...)
}

// ConvertAudioToTelegramAudio converts input audio into MP3 format.
func (f *FFmpeg) ConvertAudioToTelegramAudio(ctx context.Context, src, dst string) error {
	args := []string{"-y", "-i", src, "-c:a", "libmp3lame", "-q:a", "2", dst}
	return f.run(ctx, args...)
}

// ConvertAudioToWhatsAppPTT converts voice/audio into WhatsApp PTT format (OGG Opus, mono, 48kHz).
func (f *FFmpeg) ConvertAudioToWhatsAppPTT(ctx context.Context, src, dst string) error {
	args := []string{"-y", "-i", src, "-c:a", "libopus", "-ac", "1", "-ar", "48000", dst}
	return f.run(ctx, args...)
}

// ConvertAudioToWhatsAppAudio converts voice/audio into general WhatsApp audio format.
func (f *FFmpeg) ConvertAudioToWhatsAppAudio(ctx context.Context, src, dst string) error {
	args := []string{"-y", "-i", src, "-c:a", "libopus", "-b:a", "64k", dst}
	return f.run(ctx, args...)
}

// ConvertVideo transcodes video to MP4 (H.264 / AAC) with faststart flags.
func (f *FFmpeg) ConvertVideo(ctx context.Context, src, dst string) error {
	args := []string{
		"-y", "-i", src,
		"-c:v", "libx264",
		"-pix_fmt", "yuv420p",
		"-c:a", "aac",
		"-movflags", "+faststart",
		dst,
	}
	return f.run(ctx, args...)
}

// ConvertVideoNote crops and scales input video to a square 1:1 round video note.
func (f *FFmpeg) ConvertVideoNote(ctx context.Context, src, dst string) error {
	filter := "scale=if(gte(iw\\,ih)\\,min(640\\,ih)\\,-1):if(gte(iw\\,ih)\\,-1\\,min(640\\,iw)),crop=min(iw\\,ih):min(iw\\,ih)"
	args := []string{
		"-y", "-i", src,
		"-vf", filter,
		"-c:v", "libx264",
		"-pix_fmt", "yuv420p",
		"-c:a", "aac",
		"-movflags", "+faststart",
		dst,
	}
	return f.run(ctx, args...)
}
