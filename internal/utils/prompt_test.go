package utils

import (
	"strings"
	"testing"
)

func TestInstructionTemplate(t *testing.T) {
	s, _ := ApplyPromptTemplate("style {{from}} -> {{to}}", "text {{to}}", "auto", "English")
	if !strings.Contains(s, "style auto -> English") || !strings.HasSuffix(s, "text {{to}}") || strings.Count(s, "text {{to}}") != 1 {
		t.Fatal(s)
	}
	s, _ = ApplyPromptTemplate("{{target_lang}}: {{text}}", "hello", "auto", "Chinese")
	if s != "Chinese: hello" {
		t.Fatal(s)
	}
}
