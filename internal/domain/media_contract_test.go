package domain

import (
	"errors"
	"testing"
	"time"
)

func TestUnsupportedKindIsKnown(t *testing.T) {
	if !KindUnsupported.Known() {
		t.Fatal("unsupported kind must be claimable, otherwise every non-text media event is quarantined forever")
	}
	for _, k := range []EventKind{"telegram.unknown", "telegram.rejected", "telegram.invalid", "future.kind"} {
		if k.Known() {
			t.Fatalf("%q must stay unknown so admission quarantines it", k)
		}
	}
}

func TestMediaRefValidation(t *testing.T) {
	valid := MediaRef{Kind: MediaPhoto, MimeType: "image/jpeg", FileName: "a.jpg", Bytes: 1024}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid media rejected: %v", err)
	}
	for _, kind := range []MediaKind{MediaPhoto, MediaVideo, MediaAudio, MediaVoice, MediaDocument, MediaSticker, MediaAnimation} {
		m := valid
		m.Kind = kind
		if err := m.Validate(); err != nil {
			t.Fatalf("kind %s rejected: %v", kind, err)
		}
	}
	cases := map[string]MediaRef{
		"empty kind":    {MimeType: "image/jpeg"},
		"unknown kind":  {Kind: "hologram", MimeType: "image/jpeg"},
		"negative size": {Kind: MediaPhoto, Bytes: -1},
		"negative dim":  {Kind: MediaPhoto, Width: -1},
		"negative dur":  {Kind: MediaVoice, Duration: -time.Second},
	}
	for name, m := range cases {
		if !errors.Is(m.Validate(), ErrInvalid) {
			t.Fatalf("%s admitted", name)
		}
	}
	long := valid
	long.MimeType = string(make([]byte, 257))
	if !errors.Is(long.Validate(), ErrInvalid) {
		t.Fatal("oversized mime admitted")
	}
}

func TestEventCarriesMedia(t *testing.T) {
	ref := MessageRef{Platform: WhatsApp, Chat: "123@g.us", Author: "321@s.whatsapp.net", ID: "native"}
	e := Event{
		Key: "key", Source: WhatsApp, Kind: MessageCreate, Chat: ref.Chat, Actor: ref.Author, Target: &ref,
		Version: SourceVersion{Kind: "wa.message", Digest: "digest", StreamEpoch: "epoch"},
		Media:   &MediaRef{Kind: MediaVideo, MimeType: "video/mp4", Caption: "clip", Bytes: 4096},
	}
	if err := e.Validate(); err != nil {
		t.Fatalf("event with media rejected: %v", err)
	}
	bad := e
	bad.Media = &MediaRef{Kind: "hologram"}
	if !errors.Is(bad.Validate(), ErrInvalid) {
		t.Fatal("event with invalid media admitted")
	}
}

func TestEventGroupValidation(t *testing.T) {
	ref := MessageRef{Platform: WhatsApp, Chat: "chat", Author: "author", ID: "member"}
	e := Event{Key: "key", Source: WhatsApp, Kind: MessageCreate, Chat: ref.Chat, Actor: ref.Author, Target: &ref, Version: SourceVersion{Kind: "wa.message", Digest: "digest"}, Media: &MediaRef{Kind: MediaPhoto}, Group: &MessageGroup{ID: "album"}}
	if err := e.Validate(); err != nil {
		t.Fatal(err)
	}
	negative := int32(-1)
	for _, group := range []*MessageGroup{{}, {ID: "bad\x00id"}, {ID: "album", Index: &negative}} {
		invalid := e
		invalid.Group = group
		if !errors.Is(invalid.Validate(), ErrInvalid) {
			t.Fatal("invalid group accepted")
		}
	}
	for _, mutate := range []func(*Event){
		func(e *Event) { e.Actor = "other" },
		func(e *Event) { e.Chat = "other" },
		func(e *Event) { e.Media = nil },
		func(e *Event) { e.Kind = MessageEdit },
	} {
		invalid := e
		mutate(&invalid)
		if !errors.Is(invalid.Validate(), ErrInvalid) {
			t.Fatal("invalid group scope accepted")
		}
	}
}

func TestAdapterErrorEffectiveClass(t *testing.T) {
	if got := (AdapterError{}).EffectiveClass(); got != Permanent {
		t.Fatalf("zero class must be permanent, got %s", got)
	}
	if got := (AdapterError{Class: "nonsense"}).EffectiveClass(); got != Permanent {
		t.Fatalf("unknown class must be permanent, got %s", got)
	}
	for _, class := range []ErrorClass{Transient, RateLimited, Permission, Conflict, Uncertain, Permanent} {
		if got := (AdapterError{Class: class}).EffectiveClass(); got != class {
			t.Fatalf("class %s became %s", class, got)
		}
	}
	if got := (AdapterError{}).Error(); got != "permanent: adapter_error" {
		t.Fatalf("unexpected rendered error %q", got)
	}
}
