package media

import (
	"strings"
)

// UTF16Length returns the length Telegram counts for a text, in UTF-16 code
// units. A rune outside the basic plane counts as two.
func UTF16Length(text string) int {
	n := 0
	for _, r := range text {
		if r > 0xFFFF {
			n += 2
			continue
		}
		n++
	}
	return n
}

// splitByUTF16 cuts text so that each piece is at most maxLen UTF-16 units and
// never splits a surrogate pair.
func splitByUTF16(text string, maxLen int) []string {
	if maxLen <= 0 {
		return []string{text}
	}
	var chunks []string
	var b strings.Builder
	used := 0
	for _, r := range text {
		width := 1
		if r > 0xFFFF {
			width = 2
		}
		if used+width > maxLen && used > 0 {
			chunks = append(chunks, b.String())
			b.Reset()
			used = 0
		}
		b.WriteRune(r)
		used += width
	}
	if b.Len() > 0 || len(chunks) == 0 {
		chunks = append(chunks, b.String())
	}
	return chunks
}

// utf16CutRunes returns the rune index that ends the longest prefix of runes
// fitting maxLen UTF-16 units.
func utf16CutRunes(runes []rune, maxLen int) int {
	units := 0
	cut := 0
	for i, r := range runes {
		width := 1
		if r > 0xFFFF {
			width = 2
		}
		if units+width > maxLen {
			return i
		}
		units += width
		cut = i + 1
	}
	return cut
}

// SplitCaption splits a caption into a primary part and an overflow part, both
// bounded in UTF-16 units. If the caption fits, overflow is empty.
func SplitCaption(caption string, maxLen int) (string, string) {
	if maxLen <= 0 {
		maxLen = TelegramCaptionLimit
	}
	if UTF16Length(caption) <= maxLen {
		return caption, ""
	}
	runes := []rune(caption)
	cut := utf16CutRunes(runes, maxLen)
	if cut == 0 {
		return "", caption
	}
	searchStart := cut - 64
	if searchStart < 0 {
		searchStart = 0
	}
	for i := cut - 1; i >= searchStart; i-- {
		if runes[i] == '\n' || runes[i] == ' ' || runes[i] == '\t' {
			cut = i + 1
			break
		}
	}
	primary := strings.TrimRight(string(runes[:cut]), " \t\r\n")
	overflow := strings.TrimLeft(string(runes[cut:]), " \t\r\n")
	if primary == "" {
		primary = string(runes[:cut])
		overflow = string(runes[cut:])
	}
	return primary, overflow
}

// SplitText divides text into chunks that each fit maxLen UTF-16 units, which is
// what Telegram actually enforces. Counting runes under-splits emoji-heavy text
// and the platform then rejects the whole part.
func SplitText(text string, maxLen int) []string {
	if maxLen <= 0 {
		maxLen = TelegramTextLimit
	}
	if text == "" {
		return []string{""}
	}
	if UTF16Length(text) <= maxLen {
		return []string{text}
	}
	var chunks []string
	remainder := []rune(text)
	for len(remainder) > 0 {
		cut := utf16CutRunes(remainder, maxLen)
		if cut == 0 {
			// A single rune wider than the limit: emit it alone rather than loop.
			cut = 1
		}
		if cut >= len(remainder) {
			chunks = append(chunks, string(remainder))
			break
		}
		searchStart := cut - 128
		if searchStart < 0 {
			searchStart = 0
		}
		for i := cut - 1; i >= searchStart; i-- {
			if remainder[i] == '\n' {
				cut = i + 1
				break
			}
		}
		chunks = append(chunks, string(remainder[:cut]))
		remainder = remainder[cut:]
	}
	if len(chunks) == 0 {
		return []string{""}
	}
	return chunks
}

// UTF16ToRuneIndex converts a UTF-16 offset into a rune index, clamping to the
// text length. The bool reports whether the offset fell inside a surrogate pair.
func UTF16ToRuneIndex(text string, offset int) (int, bool) {
	if offset <= 0 {
		return 0, false
	}
	units := 0
	runeIndex := 0
	for _, r := range text {
		width := 1
		if r > 0xFFFF {
			width = 2
		}
		if units+width > offset {
			return runeIndex, true
		}
		units += width
		runeIndex++
		if units == offset {
			return runeIndex, false
		}
	}
	return runeIndex, false
}

// TextEntityRange is a UTF-16 entity span decoupled from the domain package so
// callers can rebase spans without importing domain here.
type TextEntityRange struct {
	Kind    string
	Start   int
	Length  int
	URL     string
	Mention string
}

// TrimEntitiesToRange keeps only the entities inside a chunk that begins at
// startRune of the original text, rebasing their offsets onto that chunk.
func TrimEntitiesToRange(entities []TextEntityRange, start, length int) []TextEntityRange {
	if len(entities) == 0 || length <= 0 {
		return nil
	}
	end := start + length
	out := make([]TextEntityRange, 0, len(entities))
	for _, e := range entities {
		if e.Start < start || e.Start >= end {
			continue
		}
		stop := e.Start + e.Length
		if stop > end {
			stop = end
		}
		if stop <= e.Start {
			continue
		}
		out = append(out, TextEntityRange{Kind: e.Kind, Start: e.Start - start, Length: stop - e.Start, URL: e.URL, Mention: e.Mention})
	}
	return out
}
