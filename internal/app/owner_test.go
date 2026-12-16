package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTelegramOwner(t *testing.T) {
	port := os.Getenv("TEST_REDIS_PORT")
	if port == "" {
		t.Skip("isolated redis required")
	}
	calls := make(chan string, 40)
	tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		calls <- r.URL.Path + " " + string(body)
		if strings.HasSuffix(r.URL.Path, "answerCallbackQuery") {
			fmt.Fprint(w, `{"ok":true,"result":true}`)
		} else {
			fmt.Fprint(w, `{"ok":true,"result":{"message_id":42}}`)
		}
	}))
	defer tg.Close()
	stamp := time.Now().UnixNano()
	bot := fmt.Sprint("fixture", stamp)
	key := strings.Repeat("z", 38)
	for k, v := range map[string]string{"VERCEL": "1", "STATE_BACKEND": "redis", "REDIS_HOST": "127.0.0.1", "REDIS_CACHE_PORT": port, "TELEGRAM_ENABLED": "true", "TELEGRAM_BOT_USERNAME": "demo", "TELEGRAM_BOT_TOKEN": bot, "TELEGRAM_API_BASE_URL": tg.URL, "TELEGRAM_WEBHOOK_SECRET": "fixture-hook", "TELEGRAM_SUPER_ADMIN_ID": "", "TELEGRAM_SUPER_ADMIN_IDS": "[123,456]", "TELEGRAM_ADMIN_ORIGIN": "https://test.example", "CHANNEL_MASTER_KEY": key, "PROVIDER_1_API_URL": fmt.Sprintf("https://example.invalid/%d", stamp), "TELEGRAM_ALLOWED_USER_IDS": "[321]", "ADMIN_TOKEN": strings.Repeat("a", 36)} {
		t.Setenv(k, v)
	}
	app := func() *App {
		a, e := New(t.TempDir()+"/config.yml", Options{Serverless: true})
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { a.Close(context.Background()) })
		return a
	}
	a, b := app(), app()
	post := func(target *App, path, body string, auth bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "https://test.example"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if auth {
			r.Header.Set("X-Telegram-Bot-Api-Secret-Token", "fixture-hook")
		}
		w := httptest.NewRecorder()
		target.Handler.ServeHTTP(w, r)
		return w
	}
	msg := func(id int, kind string) string {
		return fmt.Sprintf(`{"message":{"message_id":1,"from":{"id":%d},"chat":{"id":%d,"type":%q},"text":"/admin"}}`, id, id, kind)
	}
	drain := func() string {
		var s string
		for len(calls) > 0 {
			s += <-calls
		}
		return s
	}
	if post(a, "/telegram/webhook", msg(123, "private"), false).Code != 401 {
		t.Fatal("unsigned")
	}
	for _, body := range []string{msg(321, "private"), msg(123, "group")} {
		post(a, "/telegram/webhook", body, true)
		if strings.Contains(drain(), "inline_keyboard") {
			t.Fatal("unauthorized panel")
		}
	}
	post(a, "/telegram/webhook", msg(123, "private"), true)
	panel := drain()
	if !strings.Contains(panel, "inline_keyboard") || !strings.Contains(panel, "新增接口") {
		t.Fatal("no private owner panel")
	}
	ticket := regexp.MustCompile(`/tg/channel\?ticket=([0-9a-f]{48})`).FindStringSubmatch(panel)[1]
	post(b, "/telegram/webhook", msg(456, "private"), true)
	other := drain()
	if !strings.Contains(other, `"chat_id":456`) || !strings.Contains(other, "新增接口") || !strings.Contains(other, "编辑模型配置") {
		t.Fatal("second owner has no personal admin panel")
	}
	otherTicket := regexp.MustCompile(`/tg/channel\?ticket=([0-9a-f]{48})`).FindStringSubmatch(other)[1]
	otherWeb := regexp.MustCompile(`/admin/\?ticket=([0-9a-f]{48})`).FindStringSubmatch(other)[1]
	if otherTicket == ticket {
		t.Fatal("shared tickets")
	}
	click := func(id int, data string) string {
		post(b, "/telegram/webhook", fmt.Sprintf(`{"callback_query":{"id":"abc","from":{"id":%d},"message":{"message_id":42,"chat":{"type":"private","id":123}},"data":%q}}`, id, data), true)
		return drain()
	}
	toggle := func(s string) string {
		matches := regexp.MustCompile(`tb:pref:(?:on|off):[a-f0-9]{32}`).FindString(s)
		if matches == "" {
			t.Fatal("no preference button")
		}
		return matches
	}
	first := toggle(panel)
	if !strings.Contains(click(123, first), "自动翻译：开启") {
		t.Fatal("did not enable")
	}
	second := toggle(click(123, "tb:home"))
	if !strings.Contains(click(123, second), "自动翻译：关闭") {
		t.Fatal("did not disable")
	}
	click(123, first)
	if !strings.Contains(click(123, "tb:home"), "自动翻译：关闭") {
		t.Fatal("stale preference button")
	}
	if out := click(456, "tb:home"); strings.Contains(out, "editMessageText") {
		t.Fatal("cross-chat callback")
	}
	otherClick := func(data string) string {
		post(a, "/telegram/webhook", fmt.Sprintf(`{"callback_query":{"id":"b","from":{"id":456},"message":{"message_id":42,"chat":{"type":"private","id":456}},"data":%q}}`, data), true)
		return drain()
	}
	if out := otherClick(toggle(other)); !strings.Contains(out, `"chat_id":456`) || !strings.Contains(out, "自动翻译：开启") {
		t.Fatal("second admin toggle")
	}
	if !strings.Contains(click(123, "tb:home"), "自动翻译：关闭") {
		t.Fatal("cross-owner preference leak")
	}
	if !strings.Contains(otherClick(toggle(otherClick("tb:home"))), "自动翻译：关闭") {
		t.Fatal("second admin toggle off")
	}
	if out := click(321, "tb:list:0"); !strings.Contains(out, "answerCallbackQuery") || strings.Contains(out, "editMessageText") {
		t.Fatal("callback bypass")
	}
	if out := click(123, "tb:list:0"); !strings.Contains(out, "editMessageText") || !strings.Contains(out, "gpt-4o-mini") {
		t.Fatal("missing list")
	}
	ctx := context.Background()
	old, e := b.translationService.Snapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	init := func(id int, age int64) string {
		v := url.Values{}
		v.Set("auth_date", strconv.FormatInt(time.Now().Unix()-age, 10))
		v.Set("user", fmt.Sprintf(`{"id":%d}`, id))
		v.Set("query_id", fmt.Sprint(stamp))
		m := hmac.New(sha256.New, []byte("WebAppData"))
		m.Write([]byte(bot))
		h := hmac.New(sha256.New, m.Sum(nil))
		fmt.Fprintf(h, "auth_date=%s\nquery_id=%s\nuser=%s", v.Get("auth_date"), v.Get("query_id"), v.Get("user"))
		v.Set("hash", fmt.Sprintf("%x", h.Sum(nil)))
		return v.Encode()
	}
	apiKey := "private-upstream-fixture"
	submit := func(raw, endpoint string) int {
		body, _ := json.Marshal(map[string]string{"ticket": ticket, "init": raw, "url": endpoint, "key": apiKey, "models": "alpha,beta"})
		w := post(a, "/tg/channel", string(body), false)
		if strings.Contains(w.Body.String(), apiKey) {
			t.Fatal("key leaked")
		}
		return w.Code
	}
	if !strings.Contains(panel, "/admin/?ticket=") {
		t.Fatal("missing owner-only web panel")
	}
	webTicket := regexp.MustCompile(`/admin/\?ticket=([0-9a-f]{48})`).FindStringSubmatch(panel)[1]
	webAuth := func(s string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"ticket": webTicket, "init": s})
		return post(a, "/admin/session", string(body), false)
	}
	routes := func(bearer string) int {
		req := httptest.NewRequest("GET", "https://test.example/admin/routes", nil)
		req.Header.Set("Authorization", "Bearer "+bearer)
		w := httptest.NewRecorder()
		b.Handler.ServeHTTP(w, req)
		return w.Code
	}
	if routes(os.Getenv("ADMIN_TOKEN")) != 401 || webAuth(init(321, 0)).Code != 401 {
		t.Fatal("owner bypass")
	}
	if webAuth(init(456, 2)).Code != 401 {
		t.Fatal("other owner used first web ticket")
	}
	originalWeb := webTicket
	webTicket = otherWeb
	otherLogin := webAuth(init(456, 1))
	var otherSession struct{ Bearer string }
	json.Unmarshal(otherLogin.Body.Bytes(), &otherSession)
	if otherLogin.Code != 200 || otherSession.Bearer == "" || routes(otherSession.Bearer) != 200 {
		t.Fatal("second owner web login")
	}
	webTicket = originalWeb
	webInit := init(123, 1)
	res := webAuth(webInit)
	var session struct{ Bearer string }
	json.Unmarshal(res.Body.Bytes(), &session)
	if res.Code != 200 || session.Bearer == "" || routes(session.Bearer) != 200 || webAuth(webInit).Code == 200 {
		t.Fatal("owner web login or replay failed")
	}
	promptAPI := func(app *App, token, method, body string) (int, map[string]string) {
		r := httptest.NewRequest(method, "https://test.example/admin/prompt", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		app.Handler.ServeHTTP(w, r)
		var out map[string]string
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	if code, _ := promptAPI(a, "", "GET", ""); code != 401 {
		t.Fatal("no auth")
	}
	code, info := promptAPI(a, session.Bearer, "GET", "")
	if code != 200 || !strings.Contains(info["Default"], "top-tier translation expert") || !strings.Contains(panel, "提示词") {
		t.Fatalf("no prompt editor %d", code)
	}
	save := func(version, body string) int {
		v, _ := json.Marshal(map[string]string{"Version": version, "Template": body})
		code, _ := promptAPI(b, otherSession.Bearer, "PUT", string(v))
		return code
	}
	if save(info["Version"], "   ") != 400 || save(info["Version"], "CUSTOM {{from}} {{to}}") != 200 || save(info["Version"], "stale") != 409 {
		t.Fatal("save/validation/conflict")
	}
	_, updated := promptAPI(a, session.Bearer, "GET", "")
	if updated["Template"] != "CUSTOM {{from}} {{to}}" {
		t.Fatal("not shared")
	}
	if save(updated["Version"], info["Default"]) != 200 {
		t.Fatal("reset")
	}
	t.Run("LiveAccess", func(t *testing.T) {
		call := func(app *App, token, method, body string, want int) map[string]any {
			t.Helper()
			r := httptest.NewRequest(method, "https://test.example/admin/access", strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+token)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			app.Handler.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("status %d want %d", w.Code, want)
			}
			var v map[string]any
			json.Unmarshal(w.Body.Bytes(), &v)
			return v
		}
		call(a, "", "GET", "", 401)
		call(b, "fake", "PUT", `{}`, 401)
		view := func() map[string]any { return call(a, session.Bearer, "GET", "", 200) }
		old := view()["Version"]
		if !strings.Contains(panel, "授权与设置") || !strings.Contains(other, "view=access") {
			t.Fatal("buttons")
		}
		apply := func(version any, op string, uid, gid, sec int64, status int) {
			t.Helper()
			raw, _ := json.Marshal(map[string]any{"Version": version, "Action": op, "User": uid, "Chat": gid, "Seconds": sec})
			call(b, otherSession.Bearer, "PUT", string(raw), status)
		}
		check := func(uid, gid int64, allowed bool) {
			t.Helper()
			drain()
			post(a, "/telegram/webhook", fmt.Sprintf(`{"message":{"message_id":11,"chat":{"type":"group","id":%d},"from":{"id":%d},"text":"/get_group_id"}}`, gid, uid), true)
			s := drain()
			if strings.Contains(s, "这个群组的ID") != allowed || (!allowed && !strings.Contains(s, "未获翻译授权")) {
				t.Fatal(s)
			}
		}
		const group = -5100000001
		check(123, group, false)
		check(321, group, true)
		apply(old, "grant", 0, 4, 0, 400)
		apply(old, "grant", 0, 0, 0, 400)
		apply(old, "grant", -1, 0, 0, 400)
		apply(old, "grant", 1<<52, 0, 0, 400)
		apply(old, "seconds", 0, 0, 86400, 400)
		apply(old, "owner", 123, 0, 0, 400)
		apply(old, "grant", 123, group, 0, 200)
		check(123, group, true)
		check(456, group, false)
		check(123, group-1, false)
		apply(old, "grant", 0, group, 0, 409)
		change := func(op string, u, g, s int64) { t.Helper(); apply(view()["Version"], op, u, g, s, 200) }
		change("revoke", 123, group, 0)
		check(123, group, false)
		change("grant", 0, group, 0)
		check(456, group, true)
		check(456, group-1, false)
		change("grant", 456, 0, 0)
		change("revoke", 0, group, 0)
		check(456, group, true)
		check(123, group, false)
		check(456, group-1, true)
		change("revoke", 456, 0, 0)
		check(456, group, false)
		change("revoke", 321, 0, 0)
		check(321, group, false)
		check(333, group, false)
		if view()["Open"] != false {
			t.Fatal("last revoke opened bot")
		}
		apply(old, "grant", 0, group, 0, 409)
		change("seconds", 0, 0, 120)
		if view()["Seconds"] != float64(120) {
			t.Fatal("delay")
		}
		change("grant", 321, 0, 0)
		check(321, group, true)
	})
	good := init(123, 0)
	endpoint := "https://relay.example/v1"
	for _, v := range []string{init(321, 0), init(123, 600), good + "x", ""} {
		if submit(v, endpoint) != 401 {
			t.Fatal("initData bypass")
		}
	}
	if submit(good, "https://127.0.0.1/v1") != 400 {
		t.Fatal("private IP accepted")
	}
	if submit(init(456, 4), endpoint) == 200 {
		t.Fatal("cross-owner channel ticket accepted")
	}
	originalTicket := ticket
	ticket = otherTicket
	if submit(init(456, 3), "https://two.example/v1") != 200 {
		t.Fatal("second owner could not save")
	}
	ticket = originalTicket
	if code := submit(good, endpoint); code != 200 {
		t.Fatal("create", code)
	}
	if submit(good, endpoint) == 200 {
		t.Fatal("replay")
	}
	s, e := b.translationService.Snapshot(ctx)
	if e != nil || len(s.Channels) != len(old.Channels)+2 || len(s.Routes) != len(old.Routes)+4 || !s.Routes[len(s.Routes)-1].Disabled {
		t.Fatal("bad catalog", e)
	}
	if strings.Contains(fmt.Sprint(s), apiKey) {
		t.Fatal("exposed")
	}
	if v := click(123, "tb:flip:0:"+old.Version[:16]); !strings.Contains(v, "刷新") {
		t.Fatal("stale action")
	}
	action := "tb:flip:0:" + s.Version[:16]
	otherClick(action)
	click(123, action)
	snap, e := a.translationService.Snapshot(ctx)
	if e != nil || !snap.Routes[0].Disabled {
		t.Fatal("toggle lost on replay")
	}
	t.Setenv("TELEGRAM_SUPER_ADMIN_IDS", "[123]")
	removed := app()
	checkSession := func(value string) int {
		r := httptest.NewRequest("GET", "https://test.example/admin/routes", nil)
		r.Header.Set("Authorization", "Bearer "+value)
		w := httptest.NewRecorder()
		removed.Handler.ServeHTTP(w, r)
		return w.Code
	}
	if checkSession(otherSession.Bearer) != 401 || checkSession(session.Bearer) != 200 {
		t.Fatal("removed owner session remained usable or broke first owner")
	}

}
