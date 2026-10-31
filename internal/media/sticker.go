package media

import (
	"context"
	"strings"
)

func ProcessSticker(ctx context.Context, mimeType string, filename string) StickerInfo {
	mime := strings.ToLower(strings.TrimSpace(mimeType))
	name := strings.ToLower(strings.TrimSpace(filename))

	if mime == "application/x-tgsticker" || strings.HasSuffix(name, ".tgs") {
		return StickerInfo{
			MimeType:       mime,
			IsAnimated:     true,
			Degraded:       true,
			FallbackNotice: "[Unsupported animated sticker: forwarded as document]",
		}
	}

	if mime == "video/webm" || strings.HasSuffix(name, ".webm") {
		return StickerInfo{
			MimeType:       mime,
			IsVideo:        true,
			Degraded:       false,
			FallbackNotice: "",
		}
	}

	if mime == "image/webp" || strings.HasSuffix(name, ".webp") {
		return StickerInfo{
			MimeType:   "image/webp",
			IsAnimated: false,
			Degraded:   false,
		}
	}

	return StickerInfo{
		MimeType:       mime,
		Degraded:       true,
		FallbackNotice: "[Unsupported sticker format]",
	}
}
