package media

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type FFmpeg struct {
	Path    string
	Timeout time.Duration

	MaxDuration time.Duration
}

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

	var stderr tailBuffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if runCtx.Err() == context.DeadlineExceeded {
			return &ConversionError{Reason: "ffmpeg timed out after " + f.Timeout.String(), Err: ErrConversionFailed, Transient: true}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}

		if errors.Is(err, exec.ErrNotFound) {
			return &ConversionError{Reason: "ffmpeg is not installed or not on PATH", Err: ErrFFmpegUnavailable}
		}
		detail := stderr.String()
		if detail == "" {
			detail = err.Error()
		}

		transient := strings.Contains(detail, "No space left on device") || strings.Contains(detail, "Resource temporarily unavailable")
		return &ConversionError{Reason: detail, Err: ErrConversionFailed, Transient: transient}
	}
	return nil
}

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

type ConversionError struct {
	Reason string
	Err    error

	Transient bool
}

func (e *ConversionError) Error() string {
	if e.Reason == "" {
		return e.Err.Error()
	}
	return e.Err.Error() + ": " + e.Reason
}

func (e *ConversionError) Unwrap() error { return e.Err }

func (f *FFmpeg) ConvertAudioToTelegramVoice(ctx context.Context, src, dst string) error {
	args := []string{"-y", "-i", src, "-c:a", "libopus", "-b:a", "32k", "-vbr", "on", dst}
	return f.run(ctx, args...)
}

func (f *FFmpeg) ConvertAudioToTelegramAudio(ctx context.Context, src, dst string) error {
	args := []string{"-y", "-i", src, "-c:a", "libmp3lame", "-q:a", "2", dst}
	return f.run(ctx, args...)
}

func (f *FFmpeg) ConvertAudioToWhatsAppPTT(ctx context.Context, src, dst string) error {
	args := []string{"-y", "-i", src, "-c:a", "libopus", "-ac", "1", "-ar", "48000", dst}
	return f.run(ctx, args...)
}

func (f *FFmpeg) ConvertAudioToWhatsAppAudio(ctx context.Context, src, dst string) error {
	args := []string{"-y", "-i", src, "-c:a", "libopus", "-b:a", "64k", dst}
	return f.run(ctx, args...)
}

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
