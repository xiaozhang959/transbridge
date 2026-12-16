package telegrambot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"transbridge/cache"
	"transbridge/config"
	"transbridge/service"
	"unicode"
)

const (
	defaultTelegramAPIBaseURL = "https://api.telegram.org"
	defaultDeleteAfterSeconds = 60
	defaultPollTimeoutSeconds = 30
	defaultReplyDeleteNotice  = "（此消息将于 %d 秒后自动删除）"
	defaultTranslateTimeout   = 24 * time.Second
	defaultReplyTimeout       = 4 * time.Second
	usernameLookupTimeout     = 2 * time.Second
	usernameLookupCooldown    = 10 * time.Minute
)

type Bot struct {
	cfg                config.TelegramConfig
	translationService *service.TranslationService
	promptTemplate     string
	client             *apiClient
	username           string
	usernameRetryAfter time.Time
	state              cache.Cache

	mu            sync.RWMutex
	lastMessages  map[userChatKey]messageSnapshot
	autoMu        sync.Mutex
	autoLast      map[userChatKey]int64
	autoTranslate map[userChatKey]bool
	allowedChats  map[int64]struct{}
	allowedUsers  map[int64]struct{}
}

type userChatKey struct {
	SenderID int64
	ChatID   int64
}

type messageSnapshot struct {
	ChatID    int64
	MessageID int64
	Text      string
}

type senderContext struct {
	ChatID       int64
	UserID       int64
	SenderChatID int64
	KeyID        int64
	Ignore       bool
}

func New(cfg config.TelegramConfig, translationService *service.TranslationService, promptTemplate string) (*Bot, error) {
	return NewWithState(cfg, translationService, promptTemplate, nil)
}

func NewWithState(cfg config.TelegramConfig, translationService *service.TranslationService, promptTemplate string, state cache.Cache) (*Bot, error) {
	if !cfg.Enabled {
		return nil, nil
	}

	if strings.TrimSpace(cfg.BotToken) == "" {
		return nil, fmt.Errorf("telegram bot token is required when telegram bot is enabled")
	}

	if cfg.DeleteAfterSeconds <= 0 {
		cfg.DeleteAfterSeconds = defaultDeleteAfterSeconds
	}
	if cfg.PollTimeoutSeconds <= 0 {
		cfg.PollTimeoutSeconds = defaultPollTimeoutSeconds
	}
	if strings.TrimSpace(cfg.APIBaseURL) == "" {
		cfg.APIBaseURL = defaultTelegramAPIBaseURL
	}

	bot := &Bot{
		cfg:                cfg,
		translationService: translationService,
		promptTemplate:     promptTemplate,
		client:             newAPIClient(cfg.APIBaseURL, cfg.BotToken),
		username:           strings.TrimPrefix(strings.TrimSpace(cfg.BotUsername), "@"),
		state:              state,
		lastMessages:       make(map[userChatKey]messageSnapshot),
		autoLast:           make(map[userChatKey]int64),
		autoTranslate:      make(map[userChatKey]bool),
		allowedChats:       make(map[int64]struct{}),
		allowedUsers:       make(map[int64]struct{}),
	}

	for _, id := range cfg.AllowedChatIDs {
		bot.allowedChats[id] = struct{}{}
	}
	for _, id := range cfg.AllowedUserIDs {
		bot.allowedUsers[id] = struct{}{}
	}

	return bot, nil
}

func (b *Bot) Run(ctx context.Context) error {
	if err := b.ensureUsername(ctx); err != nil {
		return err
	}
	log.Printf("Telegram bot started: @%s", b.username)

	var offset int64
	for {
		select {
		case <-ctx.Done():
			log.Println("Telegram bot stopped")
			return nil
		default:
		}

		updates, err := b.client.getUpdates(ctx, offset, b.cfg.PollTimeoutSeconds)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}

			log.Printf("Telegram polling failed: %v", err)
			select {
			case <-time.After(3 * time.Second):
			case <-ctx.Done():
				return nil
			}
			continue
		}

		for _, update := range updates {
			if update.UpdateID >= offset {
				offset = update.UpdateID + 1
			}

			if update.Callback != nil {
				b.callback(ctx, update.Callback)
				continue
			}
			if update.Message == nil {
				continue
			}

			if err := b.handleMessage(ctx, update.Message); err != nil {
				log.Printf("Telegram message handling failed: %v", err)
			}
		}
	}
}

func (b *Bot) HandleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	if secret := strings.TrimSpace(b.cfg.WebhookSecret); secret != "" {
		if r.Header.Get("X-Telegram-Bot-Api-Secret-Token") != secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}

	var update telegramUpdate
	if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("invalid telegram update"))
		return
	}

	if update.Callback != nil {
		b.callback(r.Context(), update.Callback)
	} else if update.Message != nil {
		b.ensureUsernameBestEffort(r.Context())
		if err := b.handleMessage(withQueueToken(r), update.Message); err != nil {
			log.Printf("Telegram webhook message handling failed: %v", err)
		}
	}

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("OK"))
}

func (b *Bot) ensureUsernameBestEffort(ctx context.Context) {
	now := time.Now()

	b.mu.Lock()
	if strings.TrimSpace(b.username) != "" {
		b.mu.Unlock()
		return
	}
	if now.Before(b.usernameRetryAfter) {
		b.mu.Unlock()
		return
	}
	b.usernameRetryAfter = now.Add(usernameLookupCooldown)
	b.mu.Unlock()

	lookupCtx, cancel := context.WithTimeout(ctx, usernameLookupTimeout)
	defer cancel()

	me, err := b.client.getMe(lookupCtx)
	if err != nil {
		log.Printf("get telegram bot profile failed; will retry after %s: %v", usernameLookupCooldown, err)
		return
	}

	b.mu.Lock()
	if strings.TrimSpace(b.username) == "" {
		b.username = me.UserName
	}
	b.usernameRetryAfter = time.Time{}
	b.mu.Unlock()
}

func (b *Bot) ensureUsername(ctx context.Context) error {
	b.mu.RLock()
	username := strings.TrimSpace(b.username)
	b.mu.RUnlock()
	if username != "" {
		return nil
	}

	me, err := b.client.getMe(ctx)
	if err != nil {
		return fmt.Errorf("get telegram bot profile failed: %w", err)
	}

	b.mu.Lock()
	if strings.TrimSpace(b.username) == "" {
		b.username = me.UserName
	}
	b.mu.Unlock()

	return nil
}

func (b *Bot) handleMessage(ctx context.Context, message *telegramMessage) error {
	if message == nil {
		return nil
	}

	sender := resolveSender(message)
	if sender.Ignore {
		return nil
	}

	if b.owner(message, message.From) {
		b.mu.RLock()
		name := b.username
		b.mu.RUnlock()
		if cmd, _, ok := parseSlashCommand(message.Text, name); ok && cmd == "admin" {
			return b.panel(ctx, message.From.ID, 0, "home")
		}
	} else if !b.isAllowed(sender.ChatID, sender.UserID, sender.SenderChatID) {
		return b.replyUnauthorized(ctx, message, sender)
	}

	content := strings.TrimSpace(extractMessageText(message))
	if content == "" {
		return nil
	}

	b.mu.RLock()
	username := b.username
	b.mu.RUnlock()
	if command, args, ok := parseSlashCommand(content, username); ok {
		return b.handleCommand(ctx, message, command, args)
	}

	if b.handleReplyTrigger(ctx, message, content) {
		return nil
	}

	if b.handleMentionTrigger(ctx, message, content) {
		return nil
	}

	if b.handleTextPrefixTrigger(ctx, message, content) {
		return nil
	}

	b.recordLastMessage(ctx, message)

	enabled, err := b.auto(ctx, sender.ChatID, sender.KeyID, 0, "status")
	if err != nil {
		return b.replyText(ctx, message.Chat.ID, message.MessageID, "自动翻译状态读取失败，已跳过本条。可用 /ts 手动翻译。", false)
	}
	if enabled {
		return b.translateAndReply(ctx, message, content, replyOptions{
			ReplyToMessageID: message.MessageID,
			AutoDelete:       true,
		})
	}

	return nil
}

func (b *Bot) handleCommand(ctx context.Context, message *telegramMessage, command, args string) error {
	switch command {
	case "start":
		return b.replyText(ctx, message.Chat.ID, message.MessageID, startMessage(), false)
	case "get_user_id":
		sender := resolveSender(message)
		return b.replyText(ctx, message.Chat.ID, message.MessageID, formatSenderIDMessage(sender), false)
	case "get_group_id":
		if message.Chat.ID < 0 {
			return b.replyText(ctx, message.Chat.ID, message.MessageID, fmt.Sprintf("这个群组的ID是: %d", message.Chat.ID), false)
		}
		return b.replyText(ctx, message.Chat.ID, message.MessageID, "这个命令只能在群组中使用。", false)
	case "auto":
		return b.autoCommand(ctx, message, args)
	case "ts", "translate":
		return b.handleTranslateCommand(ctx, message, args)
	default:
		return nil
	}
}

func (b *Bot) handleTranslateCommand(ctx context.Context, message *telegramMessage, args string) error {
	text := strings.TrimSpace(args)
	if text != "" {
		return b.translateAndReply(ctx, message, text, replyOptions{
			ReplyToMessageID: message.MessageID,
		})
	}

	if message.ReplyToMessage != nil {
		replyText := strings.TrimSpace(extractMessageText(message.ReplyToMessage))
		if replyText != "" {
			err := b.translateAndReply(ctx, message, replyText, replyOptions{
				ReplyToMessageID: message.ReplyToMessage.MessageID,
			})
			if err == nil {
				_ = b.client.deleteMessage(ctx, message.Chat.ID, message.MessageID)
			}
			return err
		}
	}

	sender := resolveSender(message)
	lastMessage, ok := b.getLastMessage(ctx, message.Chat.ID, sender.KeyID)
	if !ok || strings.TrimSpace(lastMessage.Text) == "" {
		return b.replyText(ctx, message.Chat.ID, message.MessageID, "没有可供翻译的上一条消息。", false)
	}

	err := b.translateAndReply(ctx, message, lastMessage.Text, replyOptions{
		ReplyToMessageID: lastMessage.MessageID,
	})
	if err == nil {
		_ = b.client.deleteMessage(ctx, message.Chat.ID, message.MessageID)
	}
	return err
}

func (b *Bot) handleReplyTrigger(ctx context.Context, message *telegramMessage, content string) bool {
	if message.ReplyToMessage == nil || !isReplyTranslateTrigger(content) {
		return false
	}

	replyText := strings.TrimSpace(extractMessageText(message.ReplyToMessage))
	if replyText == "" {
		return true
	}

	if err := b.translateAndReply(ctx, message, replyText, replyOptions{
		ReplyToMessageID: message.ReplyToMessage.MessageID,
		AutoDelete:       true,
	}); err != nil {
		log.Printf("reply trigger translate failed: %v", err)
	}

	_ = b.client.deleteMessage(ctx, message.Chat.ID, message.MessageID)
	return true
}

func (b *Bot) handleMentionTrigger(ctx context.Context, message *telegramMessage, content string) bool {
	b.mu.RLock()
	username := b.username
	b.mu.RUnlock()
	if strings.TrimSpace(username) == "" {
		return false
	}
	mention := "@" + username
	if !strings.Contains(content, mention) {
		return false
	}

	text := strings.TrimSpace(strings.ReplaceAll(content, mention, ""))
	if text != "" {
		if err := b.translateAndReply(ctx, message, text, replyOptions{
			ReplyToMessageID: message.MessageID,
		}); err != nil {
			log.Printf("mention translate failed: %v", err)
		}
		return true
	}

	sender := resolveSender(message)
	lastMessage, ok := b.getLastMessage(ctx, message.Chat.ID, sender.KeyID)
	if !ok || strings.TrimSpace(lastMessage.Text) == "" {
		return true
	}

	if err := b.translateAndReply(ctx, message, lastMessage.Text, replyOptions{
		ReplyToMessageID: lastMessage.MessageID,
	}); err != nil {
		log.Printf("mention fallback translate failed: %v", err)
	}

	_ = b.client.deleteMessage(ctx, message.Chat.ID, message.MessageID)
	return true
}

func (b *Bot) handleTextPrefixTrigger(ctx context.Context, message *telegramMessage, content string) bool {
	trigger, text := parseTextTranslateTrigger(content)
	if !trigger {
		return false
	}

	if strings.TrimSpace(text) != "" {
		if err := b.translateAndReply(ctx, message, text, replyOptions{
			ReplyToMessageID: message.MessageID,
		}); err != nil {
			log.Printf("text prefix translate failed: %v", err)
		}
		return true
	}

	sender := resolveSender(message)
	lastMessage, ok := b.getLastMessage(ctx, message.Chat.ID, sender.KeyID)
	if !ok || strings.TrimSpace(lastMessage.Text) == "" {
		return true
	}

	if err := b.translateAndReply(ctx, message, lastMessage.Text, replyOptions{
		ReplyToMessageID: lastMessage.MessageID,
		AutoDelete:       true,
	}); err != nil {
		log.Printf("text prefix fallback translate failed: %v", err)
	}

	_ = b.client.deleteMessage(ctx, message.Chat.ID, message.MessageID)
	return true
}

func (b *Bot) translateAndReply(ctx context.Context, message *telegramMessage, sourceText string, options replyOptions) error {
	stopTyping := b.startTyping(ctx, message.Chat.ID)
	defer stopTyping()

	translateCtx, cancel := context.WithTimeout(ctx, defaultTranslateTimeout)
	defer cancel()

	chat := message.Chat.ID
	var id int64
	var lastEdit time.Time
	edit := func(c context.Context, body string) error {
		if id == 0 {
			sent, e := b.client.sendMessage(c, sendMessageRequest{ChatID: chat, Text: body, ReplyToMessageID: options.ReplyToMessageID, AllowWithoutReply: true})
			if e == nil {
				id = sent
			}
			return e
		}
		var response telegramAPIResponse[telegramMessage]
		e := b.client.call(c, "editMessageText", map[string]any{"chat_id": chat, "message_id": id, "text": body, "link_preview_options": map[string]bool{"is_disabled": true}}, &response)
		if e != nil && strings.Contains(e.Error(), "message is not modified") {
			return nil
		}
		return e
	}
	translateCtx = service.WithProgress(translateCtx, func(n int, kind, partial string) {
		body := fmt.Sprintf("第 %d 次翻译失败，正在%s重试…", n, kind)
		if partial != "" {
			if time.Since(lastEdit) < 1200*time.Millisecond || len([]rune(partial)) > 3950 {
				return
			}
			body = partial + " ▍"
			lastEdit = time.Now()
		}
		short, stop := context.WithTimeout(translateCtx, 1500*time.Millisecond)
		defer stop()
		if e := edit(short, body); e != nil {
			log.Print("telegram progress update unavailable")
		}
	})
	body, err := b.translationService.Translate(translateCtx, "", "", b.promptTemplate, sourceText, "auto", detectTargetLanguage(sourceText))
	cleanup := options.AutoDelete || err != nil
	if err != nil {
		body = fmt.Sprintf("翻译失败：%v", err)
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			body = "翻译超时或中断，请稍后重试。"
		}
	}
	if len([]rune(body)) > 4000 {
		body = "翻译失败：译文超过单条消息长度，请分段发送。"
		cleanup = true
	}
	if cleanup && !onVercel() {
		body += fmt.Sprintf("\n\n"+defaultReplyDeleteNotice, b.cfg.DeleteAfterSeconds)
	}
	replyCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), defaultReplyTimeout)
	defer stop()
	if e := edit(replyCtx, body); e != nil {
		if id == 0 {
			return e
		}
		// Do not strand a stale progress message if the final edit is rejected.
		stale := id
		id = 0
		if onVercel() {
			b.enqueueDelete(replyCtx, queueClient, chat, stale)
		} else {
			b.scheduleDelete(ctx, chat, stale)
		}
		if e = edit(replyCtx, body); e != nil {
			return e
		}
	}
	if cleanup {
		if onVercel() {
			b.deferReplyDeletion(ctx, chat, id, body)
		} else {
			b.scheduleDelete(ctx, chat, id)
		}
	}
	return nil
}

func (b *Bot) startTyping(ctx context.Context, chatID int64) func() {
	typingCtx, cancel := context.WithCancel(ctx)

	go b.sendTypingAction(typingCtx, chatID)

	go func() {
		ticker := time.NewTicker(4 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				b.sendTypingAction(typingCtx, chatID)
			case <-typingCtx.Done():
				return
			}
		}
	}()

	return cancel
}

func (b *Bot) sendTypingAction(ctx context.Context, chatID int64) {
	actionCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if err := b.client.sendChatAction(actionCtx, chatID, "typing"); err != nil && ctx.Err() == nil {
		log.Printf("send telegram typing action failed: %v", err)
	}
}

func (b *Bot) replyText(ctx context.Context, chatID, replyToMessageID int64, text string, autoDelete bool) error {
	sentMessageID, err := b.client.sendMessage(ctx, sendMessageRequest{
		ChatID:              chatID,
		Text:                text,
		ReplyToMessageID:    replyToMessageID,
		AllowWithoutReply:   true,
		DisableNotification: false,
	})
	if err != nil {
		return err
	}

	if autoDelete {
		b.scheduleDelete(ctx, chatID, sentMessageID)
	}

	return nil
}

func (b *Bot) scheduleDelete(ctx context.Context, chatID, messageID int64) {
	go func() {
		timer := time.NewTimer(time.Duration(b.cfg.DeleteAfterSeconds) * time.Second)
		defer timer.Stop()

		<-timer.C

		// Webhook 请求返回后 r.Context 会被取消，删除任务需要脱离请求上下文。
		deleteCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := b.client.deleteMessage(deleteCtx, chatID, messageID); err != nil {
			log.Printf("delete telegram message failed: %v", err)
		}
	}()
}

func (b *Bot) isAllowed(chatID, userID, senderChatID int64) bool {
	if len(b.allowedChats) == 0 && len(b.allowedUsers) == 0 {
		return true
	}

	if _, ok := b.allowedChats[chatID]; ok {
		return true
	}
	if senderChatID != 0 {
		if _, ok := b.allowedChats[senderChatID]; ok {
			return true
		}
	}
	if _, ok := b.allowedUsers[userID]; ok {
		return true
	}

	return false
}

func (b *Bot) recordLastMessage(ctx context.Context, message *telegramMessage) {
	text := strings.TrimSpace(extractMessageText(message))
	if text == "" {
		return
	}

	sender := resolveSender(message)
	key := userChatKey{
		SenderID: sender.KeyID,
		ChatID:   message.Chat.ID,
	}

	snapshot := messageSnapshot{
		ChatID:    message.Chat.ID,
		MessageID: message.MessageID,
		Text:      text,
	}

	if b.state == nil {
		b.mu.Lock()
		b.lastMessages[key] = snapshot
		b.mu.Unlock()
		return
	}
	{
		data, err := json.Marshal(snapshot)
		if err == nil {
			if err := b.state.Set(ctx, stateLastMessageKey(message.Chat.ID, sender.KeyID), string(data), 24*time.Hour); err != nil {
				log.Printf("save telegram last message failed: %v", err)
			}
		}
	}
}

func (b *Bot) getLastMessage(ctx context.Context, chatID, senderID int64) (messageSnapshot, bool) {
	key := userChatKey{
		SenderID: senderID,
		ChatID:   chatID,
	}

	if b.state == nil {
		b.mu.RLock()
		defer b.mu.RUnlock()
		value, ok := b.lastMessages[key]
		return value, ok
	}

	data, err := b.state.Get(ctx, stateLastMessageKey(chatID, senderID))
	if err != nil || strings.TrimSpace(data) == "" {
		return messageSnapshot{}, false
	}

	var snapshot messageSnapshot
	if err := json.Unmarshal([]byte(data), &snapshot); err != nil {
		return messageSnapshot{}, false
	}

	return snapshot, true
}

// Auto state is authoritative in Redis, never in the translation cache's L1.
func (b *Bot) auto(ctx context.Context, chatID, senderID, messageID int64, action string) (bool, error) {
	key := stateAutoTranslateKey(chatID, senderID)
	if store, ok := b.state.(*cache.RedisCache); ok {
		return store.Auto(ctx, key, messageID, action)
	}
	b.autoMu.Lock()
	defer b.autoMu.Unlock()
	k := userChatKey{ChatID: chatID, SenderID: senderID}
	current := b.autoTranslate[k]
	if b.state != nil {
		data, err := b.state.Get(ctx, key)
		if err != nil && !errors.Is(err, cache.ErrCacheMiss) {
			return false, err
		}
		if err == nil && data != "true" && data != "false" {
			return false, errors.New("invalid preference")
		}
		current = data == "true"
	}
	if action == "status" || (messageID > 0 && messageID <= b.autoLast[k]) {
		return current, nil
	}
	next := action == "on" || (action == "" && !current)
	if b.state != nil {
		if err := b.state.Set(ctx, key, fmt.Sprint(next), -1); err != nil {
			return false, err
		}
	} else {
		b.autoTranslate[k] = next
	}
	b.autoLast[k] = messageID
	return next, nil
}

func (b *Bot) autoCommand(ctx context.Context, m *telegramMessage, arg string) error {
	reply := func(v string) error { return b.replyText(ctx, m.Chat.ID, m.MessageID, v, false) }
	actor := resolveSender(m).KeyID
	target := actor
	action := ""
	hasAction := false
	explicit := false
	for _, part := range strings.Fields(strings.ToLower(arg)) {
		switch part {
		case "on", "off", "status", "toggle":
			if hasAction {
				return reply("请只选 on / off / toggle / status 之一。")
			}
			hasAction = true
			if part != "toggle" {
				action = part
			}
		default:
			id, err := strconv.ParseInt(part, 10, 64)
			if err != nil || id <= 0 || id > 1<<52-1 || explicit {
				return reply("用法：/auto on、off、toggle、status；超管可回复群成员消息或附数字 ID。")
			}
			target = id
			explicit = true
		}
	}
	group := m.Chat.Type == "group" || m.Chat.Type == "supergroup"
	if group && m.ReplyToMessage != nil {
		r := m.ReplyToMessage
		if r.From == nil || r.From.ID <= 0 || r.From.IsBot || r.SenderChat != nil || r.Chat.ID != m.Chat.ID {
			return reply("请选择本群普通用户的消息，不支持匿名身份或机器人。")
		}
		if explicit && target != r.From.ID {
			return reply("指定的 ID 与回复对象不一致，未修改。")
		}
		target = r.From.ID
	}
	if target != actor || explicit {
		if !group || m.From == nil || m.From.IsBot || m.SenderChat != nil || !b.cfg.IsOwner(m.From.ID) {
			return reply("仅超级管理员可在群内代管其他用户，请单独发送 /auto 管理自己。")
		}
		if !b.isAllowed(m.Chat.ID, target, 0) {
			return reply("该用户或群未获翻译授权，未修改。")
		}
	}
	enabled, err := b.auto(ctx, m.Chat.ID, target, m.MessageID, action)
	who := "你"
	if target != actor {
		who = fmt.Sprintf("用户 %d", target)
	}
	text := "本会话中" + who + "的自动翻译："
	if enabled {
		text += "开启"
	} else {
		text += "关闭"
	}
	if _, ok := b.state.(*cache.RedisCache); !ok {
		text += "（临时状态，实例重启或切换后可能丢失）"
	}
	if err != nil {
		log.Print("telegram preference operation failed")
		text = "自动翻译状态读写失败，未确认修改。请稍后用 /auto status 核对。"
	}
	return b.replyText(ctx, m.Chat.ID, m.MessageID, text, false)
}

func stateLastMessageKey(chatID, senderID int64) string {
	return fmt.Sprintf("telegram:last_message:%d:%d", chatID, senderID)
}

func stateAutoTranslateKey(chatID, senderID int64) string {
	return fmt.Sprintf("telegram:auto_translate:%d:%d", chatID, senderID)
}

func detectTargetLanguage(text string) string {
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			return "EN"
		}
	}
	return "ZH"
}

func resolveSender(message *telegramMessage) senderContext {
	sender := senderContext{}
	if message == nil {
		return sender
	}

	sender.ChatID = message.Chat.ID

	if message.SenderChat != nil {
		sender.SenderChatID = message.SenderChat.ID
		sender.KeyID = message.SenderChat.ID
	}

	if message.From != nil {
		sender.UserID = message.From.ID
		if sender.KeyID == 0 {
			sender.KeyID = message.From.ID
		}
		if message.From.IsBot && message.SenderChat == nil {
			sender.Ignore = true
		}
	}

	if sender.KeyID == 0 {
		sender.KeyID = sender.ChatID
	}

	return sender
}

func formatSenderIDMessage(sender senderContext) string {
	parts := []string{"当前会话标识信息："}
	parts = append(parts, fmt.Sprintf("chat_id: %d", sender.ChatID))
	if sender.UserID != 0 {
		parts = append(parts, fmt.Sprintf("user_id: %d", sender.UserID))
	}
	if sender.SenderChatID != 0 {
		parts = append(parts, fmt.Sprintf("sender_chat_id: %d", sender.SenderChatID))
	}
	return strings.Join(parts, "\n")
}

func formatUnauthorizedMessage(sender senderContext) string {
	return strings.Join([]string{
		"⚠️ 当前用户或群组没有权限使用该机器人。",
		formatSenderIDMessage(sender),
		"请将以上 ID 提供给管理员加入白名单。",
	}, "\n")
}

func (b *Bot) replyUnauthorized(ctx context.Context, message *telegramMessage, sender senderContext) error {
	return b.replyText(ctx, message.Chat.ID, message.MessageID, formatUnauthorizedMessage(sender), false)
}

func extractMessageText(message *telegramMessage) string {
	if message == nil {
		return ""
	}
	if strings.TrimSpace(message.Text) != "" {
		return message.Text
	}
	return message.Caption
}

func parseSlashCommand(text, botUsername string) (command string, args string, ok bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return "", "", false
	}

	parts := strings.Fields(trimmed)
	if len(parts) == 0 {
		return "", "", false
	}

	token := strings.TrimPrefix(parts[0], "/")
	commandParts := strings.SplitN(token, "@", 2)
	command = strings.ToLower(strings.TrimSpace(commandParts[0]))
	if command == "" {
		return "", "", false
	}

	if len(commandParts) == 2 && botUsername != "" && !strings.EqualFold(commandParts[1], botUsername) {
		return "", "", false
	}

	args = strings.TrimSpace(strings.TrimPrefix(trimmed, parts[0]))
	return command, args, true
}

func isReplyTranslateTrigger(text string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(text))
	return trimmed == "ts" || trimmed == "translate" || strings.TrimSpace(text) == "翻译"
}

func parseTextTranslateTrigger(text string) (bool, string) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false, ""
	}

	parts := strings.Fields(trimmed)
	if len(parts) == 0 {
		return false, ""
	}

	first := strings.ToLower(parts[0])
	if first != "ts" && first != "translate" && parts[0] != "翻译" {
		return false, ""
	}

	if len(parts) == 1 {
		return true, ""
	}

	return true, strings.TrimSpace(strings.TrimPrefix(trimmed, parts[0]))
}

func startMessage() string {
	return strings.Join([]string{
		"欢迎使用 TransBridge Telegram Bot！",
		"",
		"支持的命令：",
		"/ts <text> - 翻译指定文本",
		"/translate <text> - 翻译指定文本",
		"/auto on | off | status - 管理本会话自己的自动翻译；不带参数切换",
		"群内超管可回复成员消息发送 /auto on、off、toggle 或 status，也可用 /auto 数字ID on。",
		"/get_user_id - 获取你的用户ID",
		"/get_group_id - 获取当前群组ID",
		"",
		"快捷用法：",
		"1. 回复某条消息，发送 ts / translate / 翻译",
		"2. 直接发送 ts <文本> / 翻译 <文本>",
		"3. 在群里 @机器人后跟文本，也会触发翻译",
		"",
		"当前机器人不再转发请求到外部域名，而是直接使用本进程中的翻译配置。",
	}, "\n")
}

type replyOptions struct {
	ReplyToMessageID int64
	AutoDelete       bool
}

type apiClient struct {
	baseURL    string
	botToken   string
	httpClient *http.Client
}

func newAPIClient(baseURL, botToken string) *apiClient {
	return &apiClient{
		baseURL:  strings.TrimRight(baseURL, "/"),
		botToken: botToken,
		httpClient: &http.Client{
			Timeout: 70 * time.Second,
		},
	}
}

func (c *apiClient) getMe(ctx context.Context) (*telegramUser, error) {
	var response telegramAPIResponse[telegramUser]
	if err := c.call(ctx, "getMe", map[string]any{}, &response); err != nil {
		return nil, err
	}
	return &response.Result, nil
}

func (c *apiClient) getUpdates(ctx context.Context, offset int64, timeoutSeconds int) ([]telegramUpdate, error) {
	var response telegramAPIResponse[[]telegramUpdate]
	payload := map[string]any{
		"offset":          offset,
		"timeout":         timeoutSeconds,
		"allowed_updates": []string{"message", "callback_query"},
	}
	if err := c.call(ctx, "getUpdates", payload, &response); err != nil {
		return nil, err
	}
	return response.Result, nil
}

func (c *apiClient) sendMessage(ctx context.Context, request sendMessageRequest) (int64, error) {
	var response telegramAPIResponse[telegramMessage]
	if err := c.call(ctx, "sendMessage", request, &response); err != nil {
		return 0, err
	}
	return response.Result.MessageID, nil
}

func (c *apiClient) sendChatAction(ctx context.Context, chatID int64, action string) error {
	var response telegramAPIResponse[bool]
	request := sendChatActionRequest{
		ChatID: chatID,
		Action: action,
	}
	return c.call(ctx, "sendChatAction", request, &response)
}

func (c *apiClient) deleteMessage(ctx context.Context, chatID, messageID int64) error {
	var response telegramAPIResponse[bool]
	payload := map[string]any{
		"chat_id":    chatID,
		"message_id": messageID,
	}
	return c.call(ctx, "deleteMessage", payload, &response)
}

func (c *apiClient) call(ctx context.Context, method string, payload any, output any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		fmt.Sprintf("%s/bot%s/%s", c.baseURL, c.botToken, method),
		bytes.NewBuffer(body),
	)
	if err != nil {
		return err
	}

	request.Header.Set("Content-Type", "application/json")

	response, err := c.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("telegram %s transport error", method)
	}
	defer response.Body.Close()

	if err := json.NewDecoder(response.Body).Decode(output); err != nil {
		return err
	}

	switch result := output.(type) {
	case *telegramAPIResponse[telegramUser]:
		if !result.OK {
			return fmt.Errorf("telegram api error: %s", result.Description)
		}
	case *telegramAPIResponse[[]telegramUpdate]:
		if !result.OK {
			return fmt.Errorf("telegram api error: %s", result.Description)
		}
	case *telegramAPIResponse[telegramMessage]:
		if !result.OK {
			return fmt.Errorf("telegram api error: %s", result.Description)
		}
	case *telegramAPIResponse[bool]:
		if !result.OK {
			return fmt.Errorf("telegram api error: %s", result.Description)
		}
	}

	return nil
}

type telegramAPIResponse[T any] struct {
	OK          bool   `json:"ok"`
	Result      T      `json:"result"`
	Description string `json:"description"`
}

type telegramUpdate struct {
	Callback *callbackQuery   `json:"callback_query"`
	UpdateID int64            `json:"update_id"`
	Message  *telegramMessage `json:"message"`
}

type telegramMessage struct {
	MessageID      int64            `json:"message_id"`
	From           *telegramUser    `json:"from"`
	SenderChat     *telegramChat    `json:"sender_chat"`
	Chat           telegramChat     `json:"chat"`
	Text           string           `json:"text"`
	Caption        string           `json:"caption"`
	ReplyToMessage *telegramMessage `json:"reply_to_message"`
}

type telegramUser struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	UserName  string `json:"username"`
}

type telegramChat struct {
	ID    int64  `json:"id"`
	Type  string `json:"type"`
	Title string `json:"title"`
}

type sendMessageRequest struct {
	ChatID              int64  `json:"chat_id"`
	Text                string `json:"text"`
	ReplyToMessageID    int64  `json:"reply_to_message_id,omitempty"`
	AllowWithoutReply   bool   `json:"allow_sending_without_reply,omitempty"`
	DisableNotification bool   `json:"disable_notification,omitempty"`
}

type sendChatActionRequest struct {
	ChatID int64  `json:"chat_id"`
	Action string `json:"action"`
}
