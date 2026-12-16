package service

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
	"transbridge/cache"
	"transbridge/translator"
)

type Health struct {
	Result    string
	LatencyMS int64
	Until     int64
	At        int64
	RequestID string
}
type router struct {
	box    cipher.AEAD
	mu     sync.Mutex
	health map[translator.Route]Health
	store  *cache.RedisCache
}

func (s *TranslationService) UseRedis(c *cache.RedisCache) { s.pool.store = c }
func (s *TranslationService) key() string                  { return "tb:routes:" + s.modelManager.Fingerprint }
func (s *TranslationService) healthKey(r translator.Route) string {
	return fmt.Sprintf("%s:%d:%s", s.key(), r.Channel, r.Model)
}
func (s *TranslationService) health(ctx context.Context, r translator.Route) Health {
	if c := s.pool.store; c != nil {
		var h Health
		raw, err := c.Get(ctx, s.healthKey(r))
		if err == nil {
			json.Unmarshal([]byte(raw), &h)
			return h
		}
		if errors.Is(err, cache.ErrCacheMiss) {
			return h
		}
	}
	s.pool.mu.Lock()
	defer s.pool.mu.Unlock()
	return s.pool.health[r]
}
func (s *TranslationService) record(ctx context.Context, r translator.Route, h Health) {
	s.pool.mu.Lock()
	if s.pool.health == nil {
		s.pool.health = make(map[translator.Route]Health)
	}
	s.pool.health[r] = h
	s.pool.mu.Unlock()
	if c := s.pool.store; c != nil {
		body, _ := json.Marshal(h)
		if err := c.Set(ctx, s.healthKey(r), string(body), 24*time.Hour); err != nil {
			log.Print("route health write failed")
		}
	}
}
func requestID() string { var buf [8]byte; rand.Read(buf[:]); return fmt.Sprintf("%x", buf) }
func (s *TranslationService) attempt(ctx context.Context, r translator.Route, t translator.Translator, id, prompt, text, src, dst string, budget time.Duration) (string, Health) {
	start := time.Now()
	child, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	out, err := translateWithContext(child, t, prompt, text, src, dst)
	h := Health{Result: "正常", At: time.Now().Unix(), LatencyMS: time.Since(start).Milliseconds(), RequestID: id}
	if ctx.Err() != nil {
		h.Result = "请求中断"
		return "", h
	}
	if err != nil || strings.TrimSpace(out) == "" {
		out = ""
		h.Result = "响应无效或连接失败"
		h.Until = h.At + 60
		var code translator.StatusError
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			h.Result = "超时"
		case errors.As(err, &code):
			h.Result = code.Error()
			if code == 401 || code == 403 || code == 404 {
				h.Until = h.At + 600
			}
		case err == nil:
			h.Result = "空译文"
		}
	}
	log.Printf("translation id=%s channel=%d model=%q result=%s elapsed_ms=%d", id, r.Channel+1, r.Model, h.Result, h.LatencyMS)
	s.record(ctx, r, h)
	return out, h
}
func (s *TranslationService) route(ctx context.Context, c catalog, provider, model, prompt, text, src, dst string) (string, translator.Translator, error) {
	id := requestID()
	reason := "无可用模型，请检查启用状态或稍后重试"
	n := 0
	// Keep at most one previously cooling route as a last resort. Never
	// replay a route that failed during this request.
	type candidate struct {
		r     translator.Route
		t     translator.Translator
		until int64
	}
	var standby *candidate
	rows := c.Routes
	for i := 0; i <= len(rows); i++ {
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		var r translator.Route
		var t translator.Translator
		if i == len(rows) {
			if standby == nil {
				break
			}
			r, t = standby.r, standby.t
			log.Printf("translation id=%s last_resort=true", id)
		} else {
			r = rows[i]
			if r.Disabled || model != "" && model != r.Model {
				continue
			}
			var e error
			t, e = s.build(c, r)
			if e != nil || provider != "" && t.GetProvider() != provider {
				continue
			}
			if h := s.health(ctx, r); h.Until > time.Now().Unix() {
				if standby == nil || h.Until < standby.until {
					standby = &candidate{r, t, h.Until}
				}
				continue
			}
		}
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		budget := 24 * time.Second
		if deadline, ok := ctx.Deadline(); ok {
			budget = min(budget, time.Until(deadline))
		}
		if i+1 < len(rows) && model == "" {
			budget = min(budget, 8*time.Second)
		}
		out, h := s.attempt(ctx, r, t, id, prompt, text, src, dst, budget)
		if out != "" {
			return out, t, nil
		}
		reason = h.Result
		n++
		if n >= 3 {
			break
		}
	}
	if ctx.Err() != nil {
		return "", nil, ctx.Err()
	}
	return "", nil, fmt.Errorf("%s（尝试 %d 个模型，编号 %s）", reason, n, id)
}
