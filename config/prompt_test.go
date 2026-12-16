package config

import (
	"strings"
	"testing"
)

func TestDefaultPrompt(t *testing.T) {
	t.Setenv("VERCEL", "1")
	t.Setenv("PROMPT_TEMPLATE", "legacy")
	t.Setenv("PROMPT_DEFAULT_SOURCE", "builtin")
	c, e := LoadConfig("not-present.yml")
	if e != nil || !strings.Contains(c.Prompt.Template, "top-tier translation expert") {
		t.Fatal("missing default", e)
	}
	t.Setenv("PROMPT_DEFAULT_SOURCE", "")
	t.Setenv("PROMPT_TEMPLATE", "foo: x\nbar {{to}}")
	c, e = LoadConfig("not-present.yml")
	if e != nil || c.Prompt.Template != "foo: x\nbar {{to}}" {
		t.Fatal("multiline", e)
	}
}
