package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"transbridge/config"
	"transbridge/translator"
)

func TestOnlyModelRecoversImmediately(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			http.Error(w, "temporary", 500)
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()
	mm, e := translator.NewModelManager([]config.ProviderConfig{{Provider: "openai", APIURL: srv.URL, APIKey: "fixture", Models: []config.ModelConfig{{Name: "only"}}}})
	if e != nil {
		t.Fatal(e)
	}
	s := NewTranslationService(mm, nil, nil)
	call := func() (string, error) {
		return s.Translate(context.Background(), "", "", "{{input}}", "hello", "auto", "zh")
	}
	if _, err := call(); err == nil || !strings.Contains(err.Error(), "500") || hits.Load() != 1 {
		t.Fatalf("first call: %v, hits=%d", err, hits.Load())
	}
	if out, err := call(); err != nil || out != "ok" || hits.Load() != 2 {
		t.Fatalf("second call: %q %v hits=%d", out, err, hits.Load())
	}
	c, _ := s.load(context.Background())
	if s.health(context.Background(), c.Routes[0]).Until != 0 {
		t.Fatal("success did not clear cooldown")
	}
}

func TestLastResortSelection(t *testing.T) {
	hits := make(chan string, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Model string }
		json.NewDecoder(r.Body).Decode(&in)
		hits <- in.Model
		if in.Model == "active" {
			http.Error(w, "fail", 500)
			return
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()
	mm, e := translator.NewModelManager([]config.ProviderConfig{{Provider: "openai", APIURL: srv.URL, APIKey: "fixture", Models: []config.ModelConfig{{Name: "far"}, {Name: "near"}, {Name: "off"}, {Name: "active"}}}})
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	s := NewTranslationService(mm, nil, nil)
	c, _ := s.load(ctx)
	for i, r := range c.Routes {
		if r.Model == "off" {
			c.Routes[i].Disabled = true
		}
		if r.Model != "active" {
			s.record(ctx, r, Health{Until: time.Now().Unix() + map[string]int64{"near": 30, "far": 500, "off": 10}[r.Model]})
		}
	}
	out, _, err := s.route(ctx, c, "", "", "{{input}}", "hi", "auto", "zh")
	if err != nil || out != "ok" || len(hits) != 2 || <-hits != "active" || <-hits != "near" {
		t.Fatalf("wrong fallback: %v %s", err, out)
	}
	for _, model := range []string{"off", "missing"} {
		if _, _, err = s.route(ctx, c, "", model, "{{input}}", "hi", "auto", "zh"); err == nil || len(hits) != 0 {
			t.Fatal("filter bypass")
		}
	}
	if _, _, err = s.route(ctx, c, "openai", "far", "{{input}}", "hi", "auto", "zh"); err != nil || len(hits) != 1 || <-hits != "far" {
		t.Fatal("explicit route not retried", err)
	}
}
