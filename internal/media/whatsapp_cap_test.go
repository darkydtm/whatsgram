package media

import (
	"strings"
	"testing"
)

// WhatsApp measures text in UTF-16 units, and the platform maximum is unresolved
// (docs/SUPPORT_MATRIX.md records it as not established). The cap exists to bound a
// single send, so the check must count the unit the platform counts, and the name
// must not claim to be a verified platform limit.
func TestWhatsAppTextCapIsMeasuredInUTF16Units(t *testing.T) {
	// Each of these runes is two UTF-16 units, so 40000 of them is 80000 units: over
	// the cap as the platform counts, under it as a rune count.
	text := strings.Repeat("😀", 40000)
	if got := UTF16Length(text); got != 80000 {
		t.Fatalf("fixture is wrong: %d units", got)
	}
	if len([]rune(text)) >= WhatsAppTextCap {
		t.Fatalf("fixture does not distinguish units from runes: %d runes", len([]rune(text)))
	}

	chunks := SplitText(text, WhatsAppTextCap)
	if len(chunks) < 2 {
		t.Fatalf("an oversize text was not split: %d chunk(s)", len(chunks))
	}
	for i, chunk := range chunks {
		if units := UTF16Length(chunk); units > WhatsAppTextCap {
			t.Fatalf("chunk %d has %d units, over the %d cap", i, units, WhatsAppTextCap)
		}
	}
	// Nothing may be dropped: the split is a transport detail, not an edit.
	if joined := strings.Join(chunks, ""); joined != text {
		t.Fatalf("split lost %d runes", len([]rune(text))-len([]rune(joined)))
	}
}
