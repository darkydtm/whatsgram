package media

import (
	"strings"
	"testing"
)

func TestWhatsAppTextCapIsMeasuredInUTF16Units(t *testing.T) {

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

	if joined := strings.Join(chunks, ""); joined != text {
		t.Fatalf("split lost %d runes", len([]rune(text))-len([]rune(joined)))
	}
}
