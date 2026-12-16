package telegrambot

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"transbridge/config"
)

func TestAccessIdentity(t *testing.T) {
	p := Access{Rules: []Rule{{User: 22, Chat: -33}, {Chat: -44}, {User: 11}}}
	if !p.allows(-33, 22, 0) || p.allows(-33, 22, -55) || p.allows(-33, 11, -55) || p.allows(-33, 22, -44) || !p.allows(-44, 0, -44) {
		t.Fatal("send-as identity must not carry grants into another group")
	}
}
func TestAccessRotation(t *testing.T) {
	b := &Bot{cfg: config.TelegramConfig{BotToken: "111:old"}}
	key := b.accessKey()
	b.cfg.BotToken = "111:new"
	if b.accessKey() != key {
		t.Fatal("token rotation lost overrides")
	}
	b.cfg.BotToken = "222:new"
	if b.accessKey() == key {
		t.Fatal("shared bot keys")
	}
}
func TestAccessDeleteDelay(t *testing.T) {
	b := &Bot{cfg: config.TelegramConfig{WebhookSecret: "fixture", DeleteAfterSeconds: 60}}
	ctx := context.WithValue(context.Background(), queueToken{}, "fixture")
	ctx = context.WithValue(ctx, accessKey{}, Access{Seconds: 180})
	client := &http.Client{Transport: queueTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Vqs-Delay-Seconds") != "180" {
			t.Fatal("stale delay")
		}
		return &http.Response{StatusCode: 201, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})}
	if !b.enqueueDelete(context.WithoutCancel(ctx), client, -11, 123) {
		t.Fatal("queue delay")
	}
}
