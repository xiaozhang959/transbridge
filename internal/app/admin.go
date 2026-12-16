package app

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"transbridge/service"
	"transbridge/telegrambot"
	"transbridge/translator"
)

//go:embed admin.html
var panel []byte

func sign(key, expiry string) string {
	h := hmac.New(sha256.New, []byte(key))
	h.Write([]byte("transbridge-admin:" + expiry))
	return fmt.Sprintf("%x", h.Sum(nil))
}

// Owner mode never accepts legacy Web passwords or their cookies. The WebView
// keeps a short session in JS memory only; Redis stores its digest, not the bearer.
func (a *App) ownerSession(w http.ResponseWriter, r *http.Request) bool {
	c := a.Config.Telegram
	deny := func() bool { http.Error(w, "请从 Telegram 私聊 /admin 重新打开配置页", 401); return false }
	if o := r.Header.Get("Origin"); o != "" && o != c.AdminOrigin {
		return deny()
	}
	key := func(b string) string {
		return fmt.Sprintf("tb:web:v2:%x", sha256.Sum256([]byte(c.BotToken+":"+b)))
	}
	if r.Method == "POST" && r.URL.Path == "/admin/session" {
		var in struct{ Init, Ticket string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&in) != nil {
			return deny()
		}
		id, ownerID, ok := verifyLaunch(in.Init, c)
		owner := strconv.FormatInt(ownerID, 10)
		ticket, err := hex.DecodeString(in.Ticket)
		if !ok || err != nil || len(ticket) != 24 || !a.state.UseForm(r.Context(), in.Ticket, "web:"+owner, id) {
			return deny()
		}
		var b [32]byte
		if _, e := rand.Read(b[:]); e != nil {
			return deny()
		}
		session := hex.EncodeToString(b[:])
		if a.state.Set(r.Context(), key(session), owner, 15*time.Minute) != nil {
			return deny()
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"Bearer": session})
		return false
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(token) != 64 {
		return deny()
	}
	v, e := a.state.Get(r.Context(), key(token))
	ownerID, parseErr := strconv.ParseInt(v, 10, 64)
	if e != nil || parseErr != nil || !c.IsOwner(ownerID) {
		return deny()
	}
	if r.URL.Path == "/admin/logout" && r.Method == "POST" {
		if a.state.Set(r.Context(), key(token), "closed", time.Second) != nil {
			return deny()
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("true"))
		return false
	}
	if r.URL.Path == "/admin/login" {
		return deny()
	}
	return true
}
func (a *App) registerAdmin(mux *http.ServeMux) {
	token := strings.TrimSpace(os.Getenv("ADMIN_TOKEN"))
	c := a.Config.Telegram
	ownerOnly := len(c.OwnerIDs) > 0
	if ownerOnly && (!c.Enabled || c.AdminOrigin == "" || a.state == nil) {
		return
	}
	if !ownerOnly && len(token) < 32 {
		return
	}
	mux.HandleFunc("/admin/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if r.URL.Path == "/admin/" && r.Method == "GET" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if ownerOnly {
				w.Header().Set("Referrer-Policy", "no-referrer")
				w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline' https://telegram.org; style-src 'unsafe-inline'; connect-src 'self'; form-action 'none'; base-uri 'none'; frame-ancestors https://web.telegram.org https://*.telegram.org")
				w.Write([]byte(strings.Replace(string(panel), "<!--owner-->", `<script src="https://telegram.org/js/telegram-web-app.js" data-owner></script>`, 1)))
			} else {
				w.Write(panel)
			}
			return
		}
		if r.Method != "GET" && (r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Sec-Fetch-Site") == "cross-site") {
			http.Error(w, "请求被拒绝", 403)
			return
		}
		bearer := false
		if ownerOnly {
			if !a.ownerSession(w, r) {
				return
			}
		} else {
			bearer = hmac.Equal([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token))
			valid := bearer
			if c, err := r.Cookie("__Host-tb"); err == nil {
				exp, sig, _ := strings.Cut(c.Value, ".")
				ts, _ := strconv.ParseInt(exp, 10, 64)
				valid = valid || ts > time.Now().Unix() && hmac.Equal([]byte(sig), []byte(sign(token, exp)))
			}
			if !valid {
				http.Error(w, "请使用管理密钥登录", 401)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768))
		dec.DisallowUnknownFields()
		var data any
		var err error
		switch r.Method + " " + r.URL.Path {
		case "POST /admin/login", "POST /admin/logout":
			age := 3600
			if r.URL.Path == "/admin/logout" {
				age = -1
			} else if !bearer {
				http.Error(w, "请重新登录", 401)
				return
			}
			exp := strconv.FormatInt(time.Now().Unix()+int64(age), 10)
			http.SetCookie(w, &http.Cookie{Name: "__Host-tb", Value: exp + "." + sign(token, exp), Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode, Path: "/", MaxAge: age})
			data = true
		case "GET /admin/access", "PUT /admin/access":
			if !ownerOnly || a.TelegramBot == nil || a.state == nil {
				http.Error(w, "仅限 Telegram 超管", 403)
				return
			}
			if r.Method == "GET" {
				data, err = a.TelegramBot.Access(r.Context())
			} else {
				var in telegrambot.AccessChange
				if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF {
					http.Error(w, "授权参数格式错误", 400)
					return
				}
				data, err = a.TelegramBot.UpdateAccess(r.Context(), in)
			}
			if errors.Is(err, telegrambot.ErrAccessStore) {
				http.Error(w, err.Error(), 503)
				return
			}
		case "GET /admin/prompt":
			data, err = a.translationService.Prompt(r.Context(), a.Config.Prompt.Template)
		case "PUT /admin/prompt":
			var in service.PromptChange
			if dec.Decode(&in) != nil {
				http.Error(w, "提示词格式错误", 400)
				return
			}
			data, err = a.translationService.SavePrompt(r.Context(), a.Config.Prompt.Template, in)
		case "GET /admin/routes":
			data, err = a.translationService.Snapshot(r.Context())
		case "PUT /admin/routes":
			var in service.Change
			if dec.Decode(&in) != nil {
				http.Error(w, "路由格式错误", 400)
				return
			}
			err = a.translationService.Save(r.Context(), in)
			data = true
		case "POST /admin/probe":
			var row translator.Route
			if dec.Decode(&row) != nil {
				http.Error(w, "模型格式错误", 400)
				return
			}
			data, err = a.translationService.Probe(r.Context(), row, a.Config.Prompt.Template)
		default:
			http.NotFound(w, r)
			return
		}
		if err != nil {
			code := 400
			if errors.Is(err, service.ErrConflict) {
				code = 409
			}
			http.Error(w, err.Error(), code)
			return
		}
		json.NewEncoder(w).Encode(data)
	})
}
