package config

import (
	"strings"
	"testing"
)

func TestExtraChannels(t *testing.T) {
	t.Setenv("VERCEL", "1")
	t.Setenv("PROVIDER_2_API_URL", "https://example.invalid/v1/chat/completions")
	t.Setenv("PROVIDER_2_API_KEY", "fixture")
	t.Setenv("PROVIDER_2_MODELS", "fast, backup")
	c, e := LoadConfig(t.TempDir() + "/missing")
	if e != nil || len(c.Providers) != 2 || len(c.Providers[1].Models) != 2 || c.Providers[1].Models[1].Name != "backup" {
		t.Fatal("extra channel missing", e)
	}
	t.Setenv("PROVIDER_2_API_KEY", "")
	_, e = LoadConfig(t.TempDir() + "/missing")
	if e == nil || !strings.Contains(e.Error(), "PROVIDER_2") {
		t.Fatal("empty key accepted")
	}
}
