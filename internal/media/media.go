package media

import (
	"errors"
	"time"
)

// Supported media kinds.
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

// File size limits. The Bot API caps a bot upload at 50 MiB and a bot download at
// 20 MiB, so a file this bridge can receive is bounded by the lower number.
const (
	MaxTelegramBotFileSize  = 50 * 1024 * 1024 // 50MB, Bot API upload cap
	MaxTelegramDownloadSize = 20 * 1024 * 1024 // 20MB, Bot API getFile cap
	MaxTelegramPhotoSize    = 10 * 1024 * 1024 // 10MB, documented multipart photo cap
	MaxWhatsAppMediaSize    = 16 * 1024 * 1024 // 16MB, WhatsApp media message cap
	MaxWhatsAppDocumentSize = 100 * 1024 * 1024

	TelegramTextLimit    = 4096
	TelegramCaptionLimit = 1024
	// WhatsAppTextCap is a local ceiling, not a platform limit: the WhatsApp text
	// maximum is not established (docs/SUPPORT_MATRIX.md records it as unresolved),
	// so this value is chosen, not measured. It is named a cap to keep that visible.
	// Splitting at a made-up "limit" would shred a message the platform accepts.
	WhatsAppTextCap = 65536
)

// Common media errors.
var (
	ErrFileTooLarge      = errors.New("file exceeds maximum allowed size")
	ErrUnsupportedFormat = errors.New("unsupported media format")
	ErrConversionFailed  = errors.New("media conversion failed")
	// ErrFFmpegUnavailable marks a missing binary or codec, which is a deployment
	// fault rather than a bad input file.
	ErrFFmpegUnavailable = errors.New("ffmpeg unavailable")
	ErrInvalidMedia      = errors.New("invalid media payload")
)

// MediaFile represents a processed local media artifact ready for upload.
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

// StickerInfo holds sticker metadata and degradation flags.
type StickerInfo struct {
	Path           string
	MimeType       string
	IsAnimated     bool
	IsVideo        bool
	Degraded       bool
	FallbackNotice string
}

// DocumentInfo holds document metadata for pass-through transmission.
type DocumentInfo struct {
	Path     string
	Filename string
	MimeType string
	Size     int64
}
