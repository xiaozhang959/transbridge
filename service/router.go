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
	progress, _ := ctx.Value(progressKey{}).(Progress)
	used := map[translator.Route]bool{}
	seenChannel := map[int]bool{}
	var last translator.Route
	// Scan lazily: a good first choice should cost just one health lookup.
	type candidate struct {
		r     translator.Route
		t     translator.Translator
		until int64
	}
	coldUsed := false
	for n < 3 {
		var same, cold, next *candidate
		for _, r := range c.Routes {
			if ctx.Err() != nil {
				return "", nil, ctx.Err()
			}
			if r.Disabled || used[r] || model != "" && model != r.Model {
				continue
			}
			t, e := s.build(c, r)
			if e != nil || provider != "" && provider != t.GetProvider() {
				continue
			}
			h := s.health(ctx, r)
			item := &candidate{r, t, h.Until}
			if h.Until > time.Now().Unix() {
				if !coldUsed && (cold == nil || h.Until < cold.until) {
					cold = item
				}
				continue
			}
			if seenChannel[r.Channel] {
				if same == nil {
					same = item
				}
				continue
			}
			next = item
			break
		}
		if next == nil {
			next = same
		}
		if next == nil && cold != nil {
			next = cold
			coldUsed = true
			log.Printf("translation id=%s last_resort=true", id)
		}
		// A single transient failure with no alternative gets one extra try in Telegram only.
		if next == nil && n == 1 && progress != nil && transient(reason) {
			if t, e := s.build(c, last); e == nil {
				next = &candidate{r: last, t: t}
			}
		}
		if next == nil {
			break
		}
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		attemptCtx := ctx
		if n > 0 && progress != nil {
			kind := "切换模型"
			if next.r.Channel != last.Channel {
				kind = "切换渠道"
			} else if next.r == last {
				kind = "原渠道"
			}
			progress(n, kind, "")
			if next.r == last {
				select {
				case <-time.After(450 * time.Millisecond):
				case <-ctx.Done():
					return "", nil, ctx.Err()
				}
			}
			attemptCtx = translator.WithStream(ctx, func(v string) { progress(n, kind, v) })
		}
		last = next.r
		used[last] = true
		seenChannel[last.Channel] = true
		budget := 24 * time.Second
		if n < 2 && (len(c.Routes) > n+1 || progress != nil && n == 0) {
			budget = 9 * time.Second
		}
		if deadline, ok := ctx.Deadline(); ok {
			budget = min(budget, time.Until(deadline))
		}
		out, h := s.attempt(attemptCtx, last, next.t, id, prompt, text, src, dst, budget)
		n++
		if out != "" {
			return out, next.t, nil
		}
		reason = h.Result
	}
	if ctx.Err() != nil {
		return "", nil, ctx.Err()
	}
	return "", nil, fmt.Errorf("%s（尝试 %d 次，编号 %s）", reason, n, id)
}

type progressKey struct{}
type Progress func(failed int, kind, partial string)

func WithProgress(ctx context.Context, fn Progress) context.Context {
	return context.WithValue(ctx, progressKey{}, fn)
}
func transient(reason string) bool {
	return strings.HasPrefix(reason, "上游 HTTP 5") || reason == "上游 HTTP 408" || reason == "超时" || reason == "空译文" || reason == "响应无效或连接失败"
}
