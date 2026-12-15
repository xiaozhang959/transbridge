package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestNoUnsignedWebhook(t *testing.T) {
	t.Setenv("VERCEL", "1")
	t.Setenv("TELEGRAM_ENABLED", "true")
	t.Setenv("TELEGRAM_BOT_TOKEN", "fixture")
	t.Setenv("TELEGRAM_WEBHOOK_SECRET", "")
	t.Setenv("STATE_BACKEND", "memory")
	a, e := New(t.TempDir()+"/missing", Options{Serverless: true})
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close(context.Background())
	w := httptest.NewRecorder()
	a.Handler.ServeHTTP(w, httptest.NewRequest("POST", "/telegram/webhook", strings.NewReader(`{}`)))
	if w.Code == 200 {
		t.Fatal("unsigned webhook accepted")
	}
}
func TestAdmin(t *testing.T) {
	port := os.Getenv("TEST_REDIS_PORT")
	if port == "" {
		t.Skip("set TEST_REDIS_PORT to an isolated local Redis")
	}
	t.Setenv("STATE_BACKEND", "redis")
	t.Setenv("ADMIN_TOKEN", strings.Repeat("t", 32))
	t.Setenv("TELEGRAM_ENABLED", "false")
	t.Setenv("VERCEL", "1")
	t.Setenv("REDIS_HOST", "127.0.0.1")
	t.Setenv("REDIS_CACHE_PORT", port)
	t.Setenv("PROVIDER_1_API_KEY", "fixture-private")
	t.Setenv("PROVIDER_1_API_URL", fmt.Sprintf("https://example.invalid/%d", time.Now().UnixNano()))
	newApp := func() *App {
		a, e := New(t.TempDir()+"/config.yml", Options{Serverless: true})
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { a.Close(context.Background()) })
		return a
	}
	a, b := newApp(), newApp()
	call := func(a *App, method, body string, auth bool, code int) string {
		t.Helper()
		req := httptest.NewRequest(method, "https://test/admin/routes", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if auth {
			req.Header.Set("Authorization", "Bearer "+os.Getenv("ADMIN_TOKEN"))
		}
		w := httptest.NewRecorder()
		a.Handler.ServeHTTP(w, req)
		if w.Code != code || strings.Contains(w.Body.String(), "fixture-private") {
			t.Fatalf("expected %d got %d", code, w.Code)
		}
		return w.Body.String()
	}
	call(a, http.MethodGet, "", false, 401)
	var snap struct{ Version string }
	json.Unmarshal([]byte(call(a, "GET", "", true, 200)), &snap)
	payload := fmt.Sprintf(`{"Version":%q,"Routes":[{"Channel":0,"Model":"example-v2"}]}`, snap.Version)
	call(a, "PUT", payload, true, 200)
	if !strings.Contains(call(b, "GET", "", true, 200), "example-v2") {
		t.Fatal("second instance missing edit")
	}
	call(b, "PUT", payload, true, 409)
}
