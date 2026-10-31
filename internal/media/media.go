package media

import (
	"errors"
	"time"
)

type MediaKind string

const (
	KindVoice     MediaKind = "voice"
	KindAudio     MediaKind = "audio"
	KindVideo     MediaKind = "video"
	KindVideoNote MediaKind = "video_note"
	KindPhoto     MediaKind = "photo"
	KindSticker   MediaKind = "sticker"
	KindDocument  MediaKind = "document"
)

const (
	MaxTelegramBotFileSize  = 50 * 1024 * 1024
	MaxTelegramDownloadSize = 20 * 1024 * 1024
	MaxTelegramPhotoSize    = 10 * 1024 * 1024
	MaxWhatsAppMediaSize    = 16 * 1024 * 1024
	MaxWhatsAppDocumentSize = 100 * 1024 * 1024

	TelegramTextLimit    = 4096
	TelegramCaptionLimit = 1024

	WhatsAppTextCap = 65536
)

var (
	ErrFileTooLarge      = errors.New("file exceeds maximum allowed size")
	ErrUnsupportedFormat = errors.New("unsupported media format")
	ErrConversionFailed  = errors.New("media conversion failed")

	ErrFFmpegUnavailable = errors.New("ffmpeg unavailable")
	ErrInvalidMedia      = errors.New("invalid media payload")
)

type MediaFile struct {
	Path     string
	Kind     MediaKind
	MimeType string
	Filename string
	Size     int64
	Duration time.Duration
	Width    int
	Height   int
	Cleanup  func() error
}

type StickerInfo struct {
	Path           string
	MimeType       string
	IsAnimated     bool
	IsVideo        bool
	Degraded       bool
	FallbackNotice string
}

type DocumentInfo struct {
	Path     string
	Filename string
	MimeType string
	Size     int64
}
