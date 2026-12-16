package telegrambot

import (
	"context"
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"
	"time"
	"transbridge/cache"
	"transbridge/service"
)

type callbackQuery struct {
	ID      string           `json:"id"`
	From    telegramUser     `json:"from"`
	Message *telegramMessage `json:"message"`
	Data    string           `json:"data"`
}
type btn struct {
	Text string            `json:"text"`
	Data string            `json:"callback_data,omitempty"`
	Web  map[string]string `json:"web_app,omitempty"`
}

func button(text, data string) btn { return btn{Text: text, Data: "tb:" + data} }
func (b *Bot) owner(m *telegramMessage, u *telegramUser) bool {
	return m != nil && u != nil && !u.IsBot && m.SenderChat == nil && m.Chat.Type == "private" && b.cfg.IsOwner(u.ID) && m.Chat.ID == u.ID
}
func (b *Bot) callback(ctx context.Context, q *callbackQuery) {
	ok := b.owner(q.Message, &q.From) && strings.HasPrefix(q.Data, "tb:") && len(q.Data) <= 64
	ans := map[string]any{"callback_query_id": q.ID}
	if !ok {
		ans["text"] = "仅限超级管理员私聊使用"
		ans["show_alert"] = true
	}
	var ack telegramAPIResponse[bool]
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_ = b.client.call(short, "answerCallbackQuery", ans, &ack)
	if ok {
		if err := b.panel(ctx, q.From.ID, q.Message.MessageID, strings.TrimPrefix(q.Data, "tb:")); err != nil {
			_ = b.replyText(ctx, q.From.ID, 0, "面板更新失败，请重新发送 /admin。", false)
		}
	}
}
func (b *Bot) panel(ctx context.Context, ownerID, id int64, action string) error {
	var lines []string
	var keyboard [][]btn
	row := func(keys ...btn) { keyboard = append(keyboard, keys) }
	home := button("‹ 控制台", "home")
	draw := func() error {
		payload := map[string]any{"chat_id": ownerID, "text": strings.Join(lines, "\n"), "reply_markup": map[string]any{"inline_keyboard": keyboard}, "link_preview_options": map[string]bool{"is_disabled": true}}
		method := "sendMessage"
		if id > 0 {
			method = "editMessageText"
			payload["message_id"] = id
		}
		var reply telegramAPIResponse[telegramMessage]
		e := b.client.call(ctx, method, payload, &reply)
		if e != nil && strings.Contains(e.Error(), "message is not modified") {
			return nil
		}
		return e
	}
	fail := func(text string) error {
		lines = []string{"⚠️ " + text}
		row(button("刷新控制台", "home"))
		return draw()
	}
	snap, e := b.translationService.Snapshot(ctx)
	if e != nil {
		return fail("无法读取配置，请检查 Redis 连接。")
	}
	parts := strings.Split(action, ":")
	cmd := parts[0]
	prefKey := stateAutoTranslateKey(ownerID, ownerID)
	if cmd == "pref" {
		db, ok := b.state.(*cache.RedisCache)
		if !ok || len(parts) != 3 {
			return fail("请刷新面板。")
		}
		if _, err := db.PanelPreference(ctx, prefKey, parts[2], parts[1]); err != nil {
			return fail("按钮已过期或 Redis 不可用，请刷新核对状态。")
		}
		cmd = "home"
		parts = []string{cmd}
	}
	i := 0
	if len(parts) > 1 {
		n, err := strconv.Atoi(parts[1])
		if err != nil || n < 0 || n >= len(snap.Routes) {
			return fail("条目已变化，请刷新。")
		}
		i = n
	}
	data := func(name string, n int) string { return fmt.Sprintf("%s:%d:%s", name, n, snap.Version[:16]) }
	if cmd != "home" && cmd != "list" && (len(parts) != 3 || parts[2] != snap.Version[:16]) {
		return fail("配置已变化，请刷新后操作。")
	}
	now := time.Now().Unix()
	status := func(j int) string {
		h := snap.Health[j]
		if snap.Routes[j].Disabled {
			return "⚪ 已停用"
		}
		if h.Until > now {
			return "🔴 冷却中"
		}
		if h.Result == "正常" {
			return "🟢 正常"
		}
		if h.Result != "" {
			return "🟠 待复测"
		}
		return "🔹 未测试"
	}
	switch cmd {
	case "home":
		active, cooling := 0, 0
		first := "暂无可用路由"
		for j, r := range snap.Routes {
			if !r.Disabled {
				active++
				if snap.Health[j].Until > now {
					cooling++
				} else if first == "暂无可用路由" {
					first = r.Model
				}
			}
		}
		storage := "临时内存 · 不可保存"
		if snap.Persistent {
			storage = "Redis · 已连接"
		}
		lines = []string{"🌉 TransBridge  ·  管理控制台", "", storage, fmt.Sprintf("%d 个接口  /  %d 个模型  /  %d 启用  /  %d 冷却", len(snap.Channels), len(snap.Routes), active, cooling), "优先尝试：" + first, "", "点击模型查看最近一次请求、试译或调整顺序。"}
		if db, ok := b.state.(*cache.RedisCache); ok {
			var nonce [16]byte
			if _, err := rand.Read(nonce[:]); err != nil {
				return fail("无法创建安全会话")
			}
			id := fmt.Sprintf("%x", nonce[:])
			enabled, err := db.PanelPreference(ctx, prefKey, id, "view")
			if err != nil {
				return fail("无法读取私聊偏好，请刷新。")
			}
			label, state, act := "开启私聊自动翻译", "关闭", "on"
			if enabled {
				label, state, act = "关闭私聊自动翻译", "开启", "off"
			}
			lines = append(lines, "本私聊自动翻译："+state)
			row(button(label, "pref:"+act+":"+id))
		}
		row(button("🧭 模型与路由", "list:0"), button("↻ 刷新状态", "home"))
		if db, ok := b.state.(*cache.RedisCache); ok && b.cfg.AdminOrigin != "" {
			link := func(label, path, prefix string) error {
				var buf [24]byte
				if _, err := rand.Read(buf[:]); err != nil {
					return err
				}
				ticket := fmt.Sprintf("%x", buf[:])
				if err := db.Set(ctx, "tb:form:"+ticket, prefix+fmt.Sprint(ownerID), 5*time.Minute); err != nil {
					return err
				}
				suffix := ""
				if path == "/admin/access" {
					path = "/admin/"
					suffix = "&view=access"
				} else if path == "/admin/prompt" {
					path = "/admin/"
					suffix = "&view=prompt"
				}
				row(btn{Text: label, Web: map[string]string{"url": b.cfg.AdminOrigin + path + "?ticket=" + ticket + suffix}})
				return nil
			}
			if err := link("⚙ 编辑模型配置", "/admin/", "web:"); err != nil {
				return fail("无法创建安全会话")
			}
			if err := link("✍️ 翻译提示词", "/admin/prompt", "web:"); err != nil {
				return fail("无法创建提示词编辑会话")
			}
			if err := link("🔐 授权与设置", "/admin/access", "web:"); err != nil {
				return fail("无法创建授权管理会话")
			}
			if b.cfg.ChannelCreation {
				if err := link("＋ 新增接口", "/tg/channel", ""); err != nil {
					return fail("无法创建安全会话")
				}
			} else {
				lines = append(lines, "新增接口需设置 CHANNEL_MASTER_KEY。")
			}
			lines = append(lines, "表单入口 5 分钟有效，失效请刷新。")
		} else {
			lines = append(lines, "编辑表单需要 Redis 与 TELEGRAM_ADMIN_ORIGIN。")
		}

	case "list":
		start := i / 5 * 5
		lines = []string{fmt.Sprintf("🧭 翻译路由 · 第 %d 页", start/5+1), "按顺序尝试，点击查看详情。"}
		for j := start; j < min(start+5, len(snap.Routes)); j++ {
			r := snap.Routes[j]
			name := []rune(r.Model)
			if len(name) > 32 {
				name = name[:32]
			}
			row(button(fmt.Sprintf("%d · %s · %s", j+1, string(name), status(j)), data("item", j)))
		}
		nav := []btn{}
		if start > 0 {
			nav = append(nav, button("上一页", fmt.Sprintf("list:%d", start-5)))
		}
		if start+5 < len(snap.Routes) {
			nav = append(nav, button("下一页", fmt.Sprintf("list:%d", start+5)))
		}
		if len(nav) > 0 {
			row(nav...)
		}
		row(home)
	case "item", "test", "flip", "first", "up", "down":
		if len(snap.Routes) == 0 {
			return fail("没有配置模型")
		}
		r := snap.Routes[i]
		h := snap.Health[i]
		back := button("‹ 模型列表", fmt.Sprintf("list:%d", i))
		if cmd == "test" {
			h, e = b.translationService.Probe(ctx, r, b.promptTemplate)
			if e != nil {
				return fail("试译失败，请检查渠道配置。")
			}
			snap.Health[i] = h
		}
		if cmd != "item" && cmd != "test" {
			j := i
			switch cmd {
			case "flip":
				snap.Routes[i].Disabled = !r.Disabled
			case "first":
				if r.Disabled {
					return fail("请先启用此模型。")
				}
				copy(snap.Routes[1:i+1], snap.Routes[:i])
				snap.Routes[0] = r
				j = 0
			case "up", "down":
				if cmd == "up" {
					j--
				} else {
					j++
				}
				if j < 0 || j >= len(snap.Routes) {
					return fail("已到边界。")
				}
				snap.Routes[i], snap.Routes[j] = snap.Routes[j], r
			}
			if err := b.translationService.Save(ctx, service.Change{Version: snap.Version, Routes: snap.Routes}); err != nil {
				return fail(err.Error())
			}
			return b.panel(ctx, ownerID, id, fmt.Sprintf("list:%d", j))
		}
		if r.Channel < 0 || r.Channel >= len(snap.Channels) {
			return fail("接口已变化，请刷新。")
		}
		lines = []string{fmt.Sprintf("%d · %s", i+1, r.Model), snap.Channels[r.Channel], status(i)}
		if h.Result != "" {
			lines = append(lines, fmt.Sprintf("最近：%s · %d ms", h.Result, h.LatencyMS), "编号："+h.RequestID)
			if h.Until > now {
				lines = append(lines, fmt.Sprintf("冷却剩余 %d 秒", h.Until-now))
			}
		}
		text := "停用"
		if r.Disabled {
			text = "启用"
		}
		row(button("试译一次", data("test", i)), button(text, data("flip", i)))
		var moves []btn
		if i > 0 && !r.Disabled {
			moves = append(moves, button("设为首选", data("first", i)))
		}
		if i > 0 {
			moves = append(moves, button("↑ 上移", data("up", i)))
		}
		if i+1 < len(snap.Routes) {
			moves = append(moves, button("↓ 下移", data("down", i)))
		}
		if len(moves) > 0 {
			row(moves...)
		}
		row(back, home)
	default:
		return fail("菜单已过期，请刷新。")
	}
	return draw()
}
