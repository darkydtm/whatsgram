package media

import (
	"strings"
	"testing"
)

func TestUTF16LengthCountsSurrogatePairs(t *testing.T) {
	cases := map[string]int{
		"":       0,
		"abc":    3,
		"привет": 6,
		"🚀":      2,
		"a🚀b":    4,
		"😀😀😀":    6,
	}
	for text, want := range cases {
		if got := UTF16Length(text); got != want {
			t.Fatalf("%q: got %d units, want %d", text, got, want)
		}
	}
}

func TestSplitTextRespectsUTF16Budget(t *testing.T) {
	text := strings.Repeat("🚀", 5000)
	chunks := SplitText(text, TelegramTextLimit)
	if len(chunks) < 3 {
		t.Fatalf("5000 emoji need at least 3 parts at %d units, got %d", TelegramTextLimit, len(chunks))
	}
	for i, chunk := range chunks {
		if units := UTF16Length(chunk); units > TelegramTextLimit {
			t.Fatalf("chunk %d has %d units, limit is %d", i, units, TelegramTextLimit)
		}
	}
	if joined := strings.Join(chunks, ""); joined != text {
		t.Fatal("split lost or duplicated runes")
	}
}

func TestSplitTextKeepsShortTextIntact(t *testing.T) {
	if got := SplitText("hello", 4096); len(got) != 1 || got[0] != "hello" {
		t.Fatalf("short text split unnecessarily: %#v", got)
	}
	if got := SplitText("", 4096); len(got) != 1 || got[0] != "" {
		t.Fatalf("empty text: %#v", got)
	}
}

func TestSplitCaptionRespectsUTF16Budget(t *testing.T) {
	caption := strings.Repeat("😀", 1024)
	primary, overflow := SplitCaption(caption, TelegramCaptionLimit)
	if primary == "" {
		t.Fatal("primary caption must not be empty")
	}
	if units := UTF16Length(primary); units > TelegramCaptionLimit {
		t.Fatalf("primary has %d units, limit is %d", units, TelegramCaptionLimit)
	}
	if UTF16Length(primary)+UTF16Length(overflow) != UTF16Length(caption) {
		t.Fatal("caption split lost content")
	}
	if strings.Join([]string{primary, overflow}, "") != caption {
		t.Fatal("caption parts do not reassemble")
	}
}

func TestSplitCaptionShortIsAtomic(t *testing.T) {
	primary, overflow := SplitCaption("caption", 1024)
	if primary != "caption" || overflow != "" {
		t.Fatalf("short caption altered: %q / %q", primary, overflow)
	}
}

func TestUTF16ToRuneIndex(t *testing.T) {
	text := "a🚀b"
	if idx, split := UTF16ToRuneIndex(text, 0); idx != 0 || split {
		t.Fatalf("offset 0 -> %d, split %v", idx, split)
	}
	if idx, split := UTF16ToRuneIndex(text, 1); idx != 1 || split {
		t.Fatalf("offset 1 -> %d, split %v", idx, split)
	}
	if idx, split := UTF16ToRuneIndex(text, 2); idx != 1 || !split {
		t.Fatalf("offset 2 lands inside the surrogate pair: %d, split %v", idx, split)
	}
	if idx, split := UTF16ToRuneIndex(text, 3); idx != 2 || split {
		t.Fatalf("offset 3 -> %d, split %v", idx, split)
	}
	if idx, _ := UTF16ToRuneIndex(text, 99); idx != 3 {
		t.Fatalf("offset past end -> %d", idx)
	}
}

func TestTrimEntitiesToRangeRebases(t *testing.T) {
	entities := []TextEntityRange{
		{Kind: "bold", Start: 0, Length: 5},
		{Kind: "italic", Start: 10, Length: 5},
		{Kind: "code", Start: 18, Length: 6},
	}
	got := TrimEntitiesToRange(entities, 8, 10)
	if len(got) != 1 {
		t.Fatalf("expected only the fully covered entity, got %#v", got)
	}
	if got[0].Kind != "italic" || got[0].Start != 2 || got[0].Length != 5 {
		t.Fatalf("entity not rebased: %#v", got[0])
	}
	clipped := TrimEntitiesToRange(entities, 8, 5)
	if len(clipped) != 1 || clipped[0].Start != 2 || clipped[0].Length != 3 {
		t.Fatalf("entity not clipped to the chunk: %#v", clipped)
	}
	if out := TrimEntitiesToRange(nil, 0, 10); out != nil {
		t.Fatalf("nil entities produced %#v", out)
	}
}
