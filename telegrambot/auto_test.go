package telegrambot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"transbridge/cache"
	"transbridge/config"
)

type brokenStore struct{ cache.Cache }

func (brokenStore) Set(context.Context, string, string, time.Duration) error {
	return errors.New("unavailable")
}
func testAuto(t *testing.T, state cache.Cache) func(int64, string) string {
	replies := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg sendMessageRequest
		json.NewDecoder(r.Body).Decode(&msg)
		replies <- msg.Text
		w.Write([]byte(`{"ok":true,"result":{"message_id":9}}`))
	}))
	t.Cleanup(srv.Close)
	b, e := NewWithState(config.TelegramConfig{Enabled: true, BotToken: "fixture", BotUsername: "testbot", APIBaseURL: srv.URL}, nil, "", state)
	if e != nil {
		t.Fatal(e)
	}
	return func(id int64, arg string) string {
		t.Helper()
		err := b.handleCommand(context.Background(), &telegramMessage{MessageID: id, Chat: telegramChat{ID: 7}, From: &telegramUser{ID: 8}}, "auto", arg)
		if err != nil {
			t.Fatal(err)
		}
		return <-replies
	}
}
func TestAutoAcrossInstances(t *testing.T) {
	s := cache.NewMemoryCache(cache.MemoryCacheOptions{})
	defer s.Close(context.Background())
	a, b := testAuto(t, s), testAuto(t, s)
	if !strings.Contains(a(1, "on"), "开启") || !strings.Contains(b(2, "off"), "关闭") {
		t.Fatal("initial toggle")
	}
	if !strings.Contains(a(3, ""), "开启") {
		t.Fatal("stale local state overrode shared OFF")
	}
	if !strings.Contains(b(4, "status"), "开启") {
		t.Fatal("status changed state")
	}
}
func TestAutoWriteFailure(t *testing.T) {
	s := cache.NewMemoryCache(cache.MemoryCacheOptions{})
	defer s.Close(context.Background())
	a := testAuto(t, brokenStore{s})
	if r := a(1, "on"); !strings.Contains(r, "失败") {
		t.Fatal(r)
	}
}
