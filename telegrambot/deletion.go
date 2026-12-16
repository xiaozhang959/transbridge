package telegrambot

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const queueEndpoint = "https://iad1.vercel-queue.com/api/v3/topic/tg-reply-delete"

type queueToken struct{}

func onVercel() bool { return os.Getenv("VERCEL") != "" }
func withQueueToken(r *http.Request) context.Context {
	return context.WithValue(r.Context(), queueToken{}, r.Header.Get("X-Vercel-Oidc-Token"))
}
func oidc(ctx context.Context) string {
	if token, _ := ctx.Value(queueToken{}).(string); token != "" {
		return token
	}
	if path := os.Getenv("VERCEL_OIDC_TOKEN_FILE"); path != "" {
		if data, err := os.ReadFile(path); err == nil {
			return strings.TrimSpace(string(data))
		}
	}
	return os.Getenv("VERCEL_OIDC_TOKEN")
}

// No chat text or bot credentials in the queue. Sign the identifiers and
// deadline so even a forged callback cannot select an arbitrary message.
func (b *Bot) enqueueDelete(ctx context.Context, client *http.Client, chat, id int64) bool {
	delay := b.cfg.DeleteAfterSeconds
	secret := strings.TrimSpace(b.cfg.WebhookSecret)
	token := oidc(ctx)
	if secret == "" || token == "" || id <= 0 || chat == 0 || delay <= 0 || delay >= 86400 {
		return false
	}
	payload := fmt.Sprintf("tg-delete:v1:%d:%d:%d", chat, id, time.Now().Unix()+int64(delay))
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	sig := hex.EncodeToString(mac.Sum(nil))
	body, _ := json.Marshal(map[string]string{"payload": payload, "signature": sig})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, queueEndpoint, bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Vqs-Delay-Seconds", strconv.Itoa(delay))
	req.Header.Set("Vqs-Idempotency-Key", sig)
	if deployment := os.Getenv("VERCEL_DEPLOYMENT_ID"); deployment != "" {
		req.Header.Set("Vqs-Deployment-Id", deployment)
	}
	res, err := client.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 2048))
	if res.StatusCode != 201 && res.StatusCode != 202 {
		log.Printf("delete queue HTTP %d", res.StatusCode)
		return false
	}
	return true
}

var queueClient = &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (b *Bot) deferReplyDeletion(ctx context.Context, chat, id int64, translation string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
	defer cancel()
	notice := "（自动删除未确认，请手动删除）"
	if b.enqueueDelete(ctx, queueClient, chat, id) {
		notice = fmt.Sprintf("（预计 %d 秒后自动删除）", b.cfg.DeleteAfterSeconds)
	} else {
		log.Print("delete queue unavailable")
	}
	if id <= 0 {
		return
	}
	var response telegramAPIResponse[telegramMessage]
	if err := b.client.call(ctx, "editMessageText", map[string]any{"chat_id": chat, "message_id": id, "text": translation + "\n\n" + notice}, &response); err != nil {
		log.Print("delete notice update failed")
	}
}
