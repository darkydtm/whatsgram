package config

import (
	"strings"
	"testing"
	"time"
)

func TestValidateResources(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*Config)
	}{
		{"database path", func(c *Config) { c.Database.Path = " \t" }},
		{"database timeout zero", func(c *Config) { c.Database.BusyTimeout = 0 }},
		{"database timeout huge", func(c *Config) { c.Database.BusyTimeout = 25 * time.Hour }},
		{"ffmpeg", func(c *Config) { c.Media.FFmpeg = "" }},
		{"media bytes zero", func(c *Config) { c.Media.MaxBytes = 0 }},
		{"media bytes huge", func(c *Config) { c.Media.MaxBytes = 10*1024*1024*1024 + 1 }},
		{"media duration", func(c *Config) { c.Media.MaxDuration = -1 }},
		{"media timeout", func(c *Config) { c.Media.Timeout = 25 * time.Hour }},
		{"workers zero", func(c *Config) { c.Media.Workers = 0 }},
		{"workers huge", func(c *Config) { c.Media.Workers = 65 }},
		{"queue zero", func(c *Config) { c.Runtime.QueueCapacity = 0 }},
		{"queue huge", func(c *Config) { c.Runtime.QueueCapacity = 65537 }},
		{"operation timeout", func(c *Config) { c.Runtime.OperationTimeout = 0 }},
		{"attempts zero", func(c *Config) { c.Runtime.MaxAttempts = 0 }},
		{"attempts huge", func(c *Config) { c.Runtime.MaxAttempts = 101 }},
		{"retry base zero", func(c *Config) { c.Runtime.RetryBase = 0 }},
		{"retry max huge", func(c *Config) { c.Runtime.RetryMax = 25 * time.Hour }},
		{"retry relationship", func(c *Config) { c.Runtime.RetryBase = 2 * time.Minute }},
		{"shutdown timeout", func(c *Config) { c.Runtime.ShutdownTimeout = 0 }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig()
			tt.change(&c)
			if err := c.Validate(); err == nil || strings.Contains(err.Error(), c.Telegram.Token.Reveal()) {
				t.Fatal("expected secret-safe limit error")
			}
		})
	}
	c := validConfig()
	c.Media.MaxBytes = 10 * 1024 * 1024 * 1024
	c.Media.Workers = 64
	c.Runtime.QueueCapacity = 65536
	// These maxima are the adapter limits, so a value the bridge rejects at startup
	// can never pass validation first.
	c.Runtime.MaxAttempts = 20
	c.Runtime.RetryBase = time.Second
	c.Runtime.RetryMax = 5 * time.Minute
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

// Validation has to agree with the adapters that consume the values. A reconnect
// base below one millisecond, or a busy timeout below that, passes an upper-bound
// check but is refused by whatsapp.New and store.Open, and the startup error names
// no field.
func TestLowerBoundsMatchAdapterRequirements(t *testing.T) {
	for name, mutate := range map[string]func(*Config){
		"retry base nanosecond": func(c *Config) { c.Runtime.RetryBase = time.Nanosecond },
		"busy timeout zero":     func(c *Config) { c.Database.BusyTimeout = -time.Second },
	} {
		c := validConfig()
		mutate(&c)
		if err := c.Validate(); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
	if c := validConfig(); c.Validate() != nil {
		t.Fatalf("baseline rejected: %v", c.Validate())
	}
}
