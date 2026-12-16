package telegrambot

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
	"transbridge/config"
	"transbridge/service"
	"transbridge/translator"
)

func TestServerlessNoSchedulerDoesNotPromiseDeletion(t *testing.T) {
	t.Setenv("VERCEL", "1")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("VERCEL_OIDC_TOKEN_FILE", "")
	edits := make(chan string, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/model":
			w.Write([]byte(`{"choices":[{"message":{"content":"translated"}}]}`))
		case "/botfixture/sendMessage", "/botfixture/editMessageText":
			var data sendMessageRequest
			json.NewDecoder(r.Body).Decode(&data)
			edits <- data.Text
			w.Write([]byte(`{"ok":true,"result":{"message_id":123}}`))
		default:
			w.Write([]byte(`{"ok":true,"result":true}`))
		}
	}))
	defer srv.Close()
	mm, err := translator.NewModelManager([]config.ProviderConfig{{Provider: "openai", APIURL: srv.URL + "/model", APIKey: "fixture", Models: []config.ModelConfig{{Name: "test"}}}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(config.TelegramConfig{Enabled: true, BotToken: "fixture", APIBaseURL: srv.URL}, service.NewTranslationService(mm, nil, nil), "{{input}}")
	if err != nil {
		t.Fatal(err)
	}
	err = b.translateAndReply(context.Background(), &telegramMessage{Chat: telegramChat{ID: -10}, MessageID: 99}, "hello", replyOptions{ReplyToMessageID: 99, AutoDelete: true})
	if err != nil {
		t.Fatal(err)
	}
	var last string
	for len(edits) > 0 {
		last = <-edits
	}
	if !strings.Contains(last, "translated") || strings.Contains(last, "秒后自动删除") {
		t.Fatalf("unbacked notice: %q", last)
	}
}

type queueTransport func(*http.Request) (*http.Response, error)

func (f queueTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestDeletePublishedBeforeReturn(t *testing.T) {
	b, err := New(config.TelegramConfig{Enabled: true, BotToken: "fixture", WebhookSecret: "test-secret"}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/telegram/webhook", nil)
	req.Header.Set("X-Vercel-Oidc-Token", "test-token")
	t.Setenv("VERCEL_DEPLOYMENT_ID", "dpl_fixture")
	calls := 0
	start := time.Now().Unix()
	client := &http.Client{Transport: queueTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != queueEndpoint || r.Header.Get("Vqs-Delay-Seconds") != "60" || r.Header.Get("Authorization") != "Bearer test-token" || r.Header.Get("Vqs-Deployment-Id") != "dpl_fixture" {
			t.Fatal("queue headers")
		}
		var data map[string]string
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
			t.Fatal(err)
		}
		mac := hmac.New(sha256.New, []byte("test-secret"))
		mac.Write([]byte(data["payload"]))
		due, err := strconv.ParseInt(strings.TrimPrefix(data["payload"], "tg-delete:v1:-101:55:"), 10, 64)
		if err != nil || due < start+60 || due > time.Now().Unix()+60 || len(data) != 2 || data["signature"] != hex.EncodeToString(mac.Sum(nil)) {
			t.Fatal("bad job")
		}
		return &http.Response{StatusCode: 201, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})}
	if !b.enqueueDelete(withQueueToken(req), client, -101, 55) || calls != 1 {
		t.Fatal("not scheduled synchronously")
	}
}
