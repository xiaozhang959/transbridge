package telegrambot

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"transbridge/config"
	"transbridge/service"
	"transbridge/translator"
)

func TestTranslationLifecycle(t *testing.T) {
	for _, mode := range []string{"switch", "fail", "single", "broken", "queued"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("VERCEL", "1")
			t.Setenv("VERCEL_OIDC_TOKEN_FILE", "")
			t.Setenv("VERCEL_OIDC_TOKEN", "")
			queued := 0
			if mode == "queued" {
				t.Setenv("VERCEL_OIDC_TOKEN", "fixture")
				old := queueClient
				defer func() { queueClient = old }()
				queueClient = &http.Client{Transport: queueTransport(func(r *http.Request) (*http.Response, error) {
					data, _ := io.ReadAll(r.Body)
					if !strings.Contains(string(data), "tg-delete:v1:-42:500:") || r.Header.Get("Vqs-Delay-Seconds") != "60" {
						t.Fatal("not deleting the correct bot reply")
					}
					queued++
					return &http.Response{StatusCode: 201, Body: io.NopCloser(strings.NewReader("{}"))}, nil
				})}
			}
			var mu sync.Mutex
			var events []string
			var ids []int64
			var routes []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				var body struct {
					Text, Model string
					Stream      bool
					ID          int64 `json:"message_id"`
				}
				json.NewDecoder(r.Body).Decode(&body)
				if strings.HasPrefix(r.URL.Path, "/bot") {
					if strings.HasSuffix(r.URL.Path, "sendChatAction") {
						fmt.Fprint(w, `{"ok":true,"result":true}`)
						return
					}
					events = append(events, body.Text)
					ids = append(ids, body.ID)
					fmt.Fprint(w, `{"ok":true,"result":{"message_id":500}}`)
					return
				}
				routes = append(routes, body.Model)
				if len(routes) == 1 || mode == "fail" || mode == "queued" {
					http.Error(w, "PRIVATE", 500)
					return
				}
				if !body.Stream {
					t.Error("retry did not request stream")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")
				w.(http.Flusher).Flush()
				if mode == "broken" {
					return
				}
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\" world\"}}]}\n\ndata: [DONE]\n\n")
			}))
			defer srv.Close()
			providers := []config.ProviderConfig{{Provider: "openai", APIURL: srv.URL + "/a", APIKey: "fixture", Models: []config.ModelConfig{{Name: "first"}}}}
			if mode != "single" {
				providers[0].Models = append(providers[0].Models, config.ModelConfig{Name: "same"})
				providers = append(providers, config.ProviderConfig{Provider: "openai", APIURL: srv.URL + "/b", APIKey: "fixture", Models: []config.ModelConfig{{Name: "other"}}})
			}
			mm, e := translator.NewModelManager(providers)
			if e != nil {
				t.Fatal(e)
			}
			b, _ := New(config.TelegramConfig{Enabled: true, APIBaseURL: srv.URL, BotToken: "test", WebhookSecret: "fixture"}, service.NewTranslationService(mm, nil, nil), "{{input}}")
			err := b.translateAndReply(context.Background(), &telegramMessage{MessageID: 10, Chat: telegramChat{ID: -42}}, "hi", replyOptions{ReplyToMessageID: 10, AutoDelete: mode != "queued"})
			mu.Lock()
			defer mu.Unlock()
			if err != nil || len(events) < 2 || !strings.Contains(events[0], "重试") || len(routes) < 2 || len(routes) > 3 || mode != "single" && routes[1] != "other" {
				t.Fatalf("routes=%v events=%v err=%v", routes, events, err)
			}
			for _, id := range ids[1:] {
				if id != 500 {
					t.Fatalf("not editing same reply: %v", ids)
				}
			}
			last := events[len(events)-1]
			if mode == "queued" {
				if queued != 1 || !strings.Contains(last, "翻译失败") || !strings.Contains(last, "60 秒后自动删除") {
					t.Fatalf("queue count %d last %q", queued, last)
				}
				return
			}
			if !strings.Contains(last, "手动删除") || strings.Contains(last, "PRIVATE") {
				t.Fatal(last)
			}
			if mode == "fail" || mode == "broken" {
				if !strings.Contains(last, "翻译失败") || !strings.Contains(last, "编号") {
					t.Fatal(last)
				}
			} else if !strings.Contains(last, "hello world") || !strings.Contains(events[1], "hello") {
				t.Fatal(events)
			}
		})
	}
}
