package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"transbridge/config"
	"transbridge/translator"
)

func TestAllFailed(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { count.Add(1); http.Error(w, "PRIVATE", 429) }))
	defer srv.Close()
	m, e := translator.NewModelManager([]config.ProviderConfig{{Provider: "openai", APIURL: srv.URL, APIKey: "test", Models: []config.ModelConfig{{Name: "bad"}, {Name: "second"}}}})
	if e != nil {
		t.Fatal(e)
	}
	s := NewTranslationService(m, nil, nil)
	for i := 0; i < 2; i++ {
		_, e = s.Translate(context.Background(), "", "", "{{input}}", "hello", "auto", "zh")
		if e == nil || !strings.Contains(e.Error(), "429") || strings.Contains(e.Error(), "PRIVATE") || !strings.Contains(e.Error(), "编号") {
			t.Fatal(e)
		}
	}
	// First request tries both, the next gets one last-resort probe.
	if count.Load() != 3 {
		t.Fatal(count.Load())
	}
}
func TestTimeoutFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			time.Sleep(1100 * time.Millisecond)
			return
		}
		w.Write([]byte(`{"message":{"content":"ok"}}`))
	}))
	defer srv.Close()
	m, e := translator.NewModelManager([]config.ProviderConfig{{Provider: "openai", APIURL: srv.URL + "/slow", APIKey: "test", Timeout: 1, Models: []config.ModelConfig{{Name: "first"}}}, {Provider: "ollama", APIURL: srv.URL, Models: []config.ModelConfig{{Name: "second"}}}})
	if e != nil {
		t.Fatal(e)
	}
	s := NewTranslationService(m, nil, nil)
	out, e := s.Translate(context.Background(), "", "", "{{input}}", "hello", "auto", "zh")
	if e != nil || out != "ok" {
		t.Fatal(out, e)
	}
}
