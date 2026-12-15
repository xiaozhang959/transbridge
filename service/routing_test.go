package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"transbridge/config"
	"transbridge/translator"
)

func TestFallbackAndCooldown(t *testing.T) {
	var failures atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Model string }
		json.NewDecoder(r.Body).Decode(&in)
		if in.Model == "bad" {
			failures.Add(1)
			http.Error(w, "PRIVATE", 404)
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"你好"}}]}`))
	}))
	defer srv.Close()
	mm, err := translator.NewModelManager([]config.ProviderConfig{{Provider: "openai", APIURL: srv.URL, APIKey: "test", IsDefault: true, Models: []config.ModelConfig{{Name: "bad", Weight: 100}, {Name: "ok", Weight: 1}}}})
	if err != nil {
		t.Fatal(err)
	}
	s := NewTranslationService(mm, nil, nil)
	for i := 0; i < 2; i++ {
		out, e := s.Translate(context.Background(), "", "", "{{input}}", "hello", "auto", "zh")
		if out != "你好" || e != nil {
			t.Fatalf("no fallback: %q %v", out, e)
		}
	}
	if failures.Load() != 1 {
		t.Fatalf("expected one failed call, got %d", failures.Load())
	}
	_, err = s.Translate(context.Background(), "openai", "missing", "{{input}}", "hello", "auto", "zh")
	if err == nil || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal(err)
	}
}
