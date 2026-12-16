package app

import (
	"crypto/hmac"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"transbridge/config"
)

//go:embed channel.html
var channelForm []byte

// Validate the Telegram-signed fields, not initDataUnsafe or client-side IDs.
func verifyLaunch(raw string, c config.TelegramConfig) (string, int64, bool) {
	values, e := url.ParseQuery(raw)
	if e != nil || len(c.OwnerIDs) == 0 || c.BotToken == "" || len(values["hash"]) != 1 {
		return "", 0, false
	}
	digest, e := hex.DecodeString(values.Get("hash"))
	if e != nil || len(digest) != sha256.Size {
		return "", 0, false
	}
	values.Del("hash")
	var rows []string
	for k, vs := range values {
		if len(vs) != 1 || strings.ContainsAny(k, "=\n\r") || strings.ContainsAny(vs[0], "\n\r") {
			return "", 0, false
		}
		rows = append(rows, k+"="+vs[0])
	}
	sort.Strings(rows)
	secret := hmac.New(sha256.New, []byte("WebAppData"))
	secret.Write([]byte(c.BotToken))
	mac := hmac.New(sha256.New, secret.Sum(nil))
	mac.Write([]byte(strings.Join(rows, "\n")))
	if !hmac.Equal(mac.Sum(nil), digest) {
		return "", 0, false
	}
	ts, e := strconv.ParseInt(values.Get("auth_date"), 10, 64)
	now := time.Now().Unix()
	if e != nil || ts < now-300 || ts > now+15 {
		return "", 0, false
	}
	var user struct {
		ID int64 `json:"id"`
	}
	if json.Unmarshal([]byte(values.Get("user")), &user) != nil || !c.IsOwner(user.ID) {
		return "", 0, false
	}
	return hex.EncodeToString(digest), user.ID, true
}
func (a *App) registerMini(mux *http.ServeMux) {
	c := a.Config.Telegram
	if !c.Enabled || len(c.OwnerIDs) == 0 || a.state == nil || !c.ChannelCreation || c.AdminOrigin == "" {
		return
	}
	mux.HandleFunc("/tg/channel", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline' https://telegram.org; style-src 'unsafe-inline'; connect-src 'self'; form-action 'none'; base-uri 'none'; frame-ancestors https://web.telegram.org https://*.telegram.org")
		if r.Method == "GET" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(channelForm)
			return
		}
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "不支持的请求", 405)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && origin != c.AdminOrigin {
			http.Error(w, "请通过配置的管理域名打开", 403)
			return
		}
		var in struct{ Init, URL, Key, Models, Ticket string }
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
		dec.DisallowUnknownFields()
		if dec.Decode(&in) != nil {
			http.Error(w, "无效的表单", 400)
			return
		}
		session, ownerID, valid := verifyLaunch(in.Init, c)
		ticket, e := hex.DecodeString(in.Ticket)
		if !valid || e != nil || len(ticket) != 24 {
			http.Error(w, "身份验证失败或已过期，请在私聊中重新发送 /admin", 401)
			return
		}
		if err := a.translationService.AddChannel(r.Context(), in.URL, in.Key, in.Models, in.Ticket, strconv.FormatInt(ownerID, 10), session); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"ok":true}`))
	})
}
