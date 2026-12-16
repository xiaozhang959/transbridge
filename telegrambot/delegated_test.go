package telegrambot

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"transbridge/config"
)

func TestDelegatedAuto(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"ok":true,"result":{"message_id":15}}`))
	}))
	defer srv.Close()
	b, _ := New(config.TelegramConfig{Enabled: true, BotToken: "fixture", APIBaseURL: srv.URL, OwnerIDs: map[int64]struct{}{11: {}, 12: {}}}, nil, "")
	ctx := context.Background()
	chat := telegramChat{ID: -20, Type: "supergroup"}
	target := &telegramMessage{From: &telegramUser{ID: 99}, Chat: chat, MessageID: 1}
	call := func(actor, id int64, arg string, reply *telegramMessage) {
		t.Helper()
		if err := b.handleMessage(ctx, &telegramMessage{From: &telegramUser{ID: actor}, Chat: chat, MessageID: id, ReplyToMessage: reply, Text: "/auto " + arg}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(user int64, want bool) {
		t.Helper()
		v, _ := b.auto(ctx, -20, user, 0, "status")
		if v != want {
			t.Fatalf("user=%d want %v", user, want)
		}
	}
	call(11, 2, "on", target)
	check(99, true)
	check(11, false)
	call(32, 3, "off", target)
	check(99, true)
	call(12, 4, "99 toggle", nil)
	call(12, 4, "99 toggle", nil)
	check(99, false)
	call(11, 5, "on 99", nil)
	check(99, true)
	call(11, 6, "off", nil)
	check(99, true)
	check(11, false)
	target.From.IsBot = true
	call(11, 7, "off", target)
	check(99, true)
	if v, _ := b.auto(ctx, -30, 99, 0, "status"); v {
		t.Fatal("wrong chat")
	}
}
