package translator

import (
	"strings"
	"testing"
)

func TestStreamOnlyPublishesCompletedTranslation(t *testing.T) {
	for _, v := range []struct {
		raw        string
		ollama, ok bool
	}{
		{`{"message":{"content":"hello"},"done":true}`, true, true},
		{`{"message":{"content":"hello"},"done":false}`, true, false},
		{`data: {"choices":[{"delta":{"reasoning_content":"private"}}]}

data: {"choices":[{"delta":{"content":"hello"},"finish_reason":"stop"}]}`, false, true},
		{`data: {"choices":[{"delta":{"content":"hello"}}]}

data: {"error":{"message":"private"}}`, false, false},
	} {
		var last string
		out, e := readStream(strings.NewReader(v.raw), v.ollama, func(s string) {
			last = s
			if strings.Contains(s, "private") {
				t.Fatal("raw upstream data")
			}
		})
		if v.ok != (e == nil) || v.ok && (last != "hello" || out != "hello") || !v.ok && out != "" {
			t.Fatal("incorrect stream result", e)
		}
	}
}
