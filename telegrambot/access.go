package telegrambot

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"transbridge/cache"
	"transbridge/service"
)

// A rule matches a user, a chat, or the intersection of both.
type Rule struct{ User, Chat int64 }
type Access struct {
	Version string
	Open    bool
	Rules   []Rule
	Seconds int
	Quiet   bool
}
type AccessChange struct {
	Version, Action string
	User, Chat      int64
	Seconds         int
}
type accessKey struct{}

var ErrAccessStore = errors.New("授权配置暂不可用，请稍后重试")

func (b *Bot) accessKey() string {
	// A token rotation must not resurrect revoked environment grants.
	bot, _, _ := strings.Cut(b.cfg.BotToken, ":")
	return fmt.Sprintf("tb:tg:access:v1:%x", sha256.Sum256([]byte(bot)))
}
func (b *Bot) accessDefaults() Access {
	p := Access{Seconds: b.cfg.DeleteAfterSeconds, Rules: []Rule{}}
	for _, id := range b.cfg.AllowedUserIDs {
		if id > 0 {
			p.Rules = append(p.Rules, Rule{User: id})
		}
	}
	for _, id := range b.cfg.AllowedChatIDs {
		if id != 0 {
			p.Rules = append(p.Rules, Rule{Chat: id})
		}
	}
	p.Open = len(b.cfg.AllowedUserIDs) == 0 && len(b.cfg.AllowedChatIDs) == 0
	raw, _ := json.Marshal(p)
	p.Version = fmt.Sprintf("seed-%x", sha256.Sum256(raw))
	return p
}
func (p Access) allows(chat, user, as int64) bool {
	if p.Open {
		return true
	}
	for _, r := range p.Rules {
		if r.User > 0 {
			if as == 0 && r.User == user && (r.Chat == 0 || r.Chat == chat) {
				return true
			}
		} else if r.Chat != 0 && r.Chat == chat {
			return true
		}
	}
	return false
}
func (b *Bot) readAccess(ctx context.Context) (Access, string, error) {
	db, ok := b.state.(*cache.RedisCache)
	if !ok {
		return b.accessDefaults(), "", nil
	}
	raw, e := db.Get(ctx, b.accessKey())
	if errors.Is(e, cache.ErrCacheMiss) {
		return b.accessDefaults(), "", nil
	}
	var p Access
	if e != nil || json.Unmarshal([]byte(raw), &p) != nil || p.Version == "" || p.Seconds <= 0 || p.Rules == nil || p.Open && len(p.Rules) != 0 {
		return Access{}, "", ErrAccessStore
	}
	return p, raw, nil
}
func (b *Bot) Access(ctx context.Context) (Access, error) {
	p, _, err := b.readAccess(ctx)
	return p, err
}
func (b *Bot) policy(ctx context.Context) Access {
	if p, ok := ctx.Value(accessKey{}).(Access); ok {
		return p
	}
	return b.accessDefaults()
}
func (b *Bot) UpdateAccess(ctx context.Context, c AccessChange) (Access, error) {
	db, ok := b.state.(*cache.RedisCache)
	if !ok {
		return Access{}, ErrAccessStore
	}
	p, raw, err := b.readAccess(ctx)
	if err != nil {
		return Access{}, err
	}
	if c.Version != p.Version {
		return Access{}, service.ErrConflict
	}
	r := Rule{User: c.User, Chat: c.Chat}
	bad := errors.New("请核对操作、用户正整数 ID 和群组负整数 ID")
	if c.Action != "seconds" && c.Seconds != 0 {
		return Access{}, bad
	}
	switch c.Action {
	case "grant", "revoke":
		if r == (Rule{}) || r.User < 0 || r.User >= 1<<52 || r.Chat <= -(1<<52) || r.Chat >= 1<<52 {
			return Access{}, bad
		}
		if c.Action == "grant" {
			if r.Chat > 0 {
				return Access{}, bad
			}
			if slices.Contains(p.Rules, r) {
				return Access{}, errors.New("这条授权已存在")
			}
			if len(p.Rules) >= 1000 {
				return Access{}, errors.New("授权已达 1000 条")
			}
			p.Rules = append(p.Rules, r)
		} else {
			if !slices.Contains(p.Rules, r) {
				return Access{}, errors.New("未找到该授权")
			}
			p.Rules = slices.DeleteFunc(p.Rules, func(item Rule) bool { return item == r })
		}
		p.Open = false
	case "seconds":
		if r != (Rule{}) || c.Seconds < 10 || c.Seconds > 3600 {
			return Access{}, errors.New("清理时间须为 10 至 3600 秒")
		}
		p.Seconds = c.Seconds
	case "quiet", "notify":
		if r != (Rule{}) {
			return Access{}, bad
		}
		p.Quiet = c.Action == "quiet"
	default:
		return Access{}, bad
	}
	var rev [16]byte
	if _, err = rand.Read(rev[:]); err != nil {
		return Access{}, ErrAccessStore
	}
	p.Version = fmt.Sprintf("%x", rev)
	next, _ := json.Marshal(p)
	saved, err := db.CompareAndSet(ctx, b.accessKey(), "", raw, string(next))
	if err != nil {
		return Access{}, ErrAccessStore
	}
	if !saved {
		return Access{}, service.ErrConflict
	}
	return p, nil
}
