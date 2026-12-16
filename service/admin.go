package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"transbridge/translator"
)

type Snapshot struct {
	Version    string
	Routes     []translator.Route
	Channels   []string
	Health     []Health
	Persistent bool
}
type Change struct {
	Version string
	Routes  []translator.Route
}

var ErrConflict = errors.New("配置已变化，请刷新后重试")

func (s *TranslationService) Snapshot(ctx context.Context) (Snapshot, error) {
	c, err := s.load(ctx)
	rows := c.Routes
	if err != nil {
		return Snapshot{}, err
	}
	snap := Snapshot{Routes: rows, Channels: s.modelManager.Channels(), Persistent: s.pool.store != nil}
	for i := range snap.Channels {
		t, _ := s.modelManager.Build(translator.Route{Channel: i, Model: "info"})
		if u, e := url.Parse(t.GetAPIURL()); e == nil {
			snap.Channels[i] += " · " + u.Hostname()
		}
	}
	for i := range c.Entries {
		p, e := s.open(c, i)
		if e != nil {
			return Snapshot{}, e
		}
		u, e := url.Parse(p.URL)
		if e != nil {
			return Snapshot{}, errStore
		}
		snap.Channels = append(snap.Channels, fmt.Sprintf("%02d · %s", len(snap.Channels)+1, u.Hostname()))
	}
	snap.Version = s.version(c)
	for _, r := range rows {
		r.Disabled = false
		snap.Health = append(snap.Health, s.health(ctx, r))
	}
	return snap, nil
}
func (s *TranslationService) Save(ctx context.Context, in Change) error {
	if s.pool.store == nil {
		return errors.New("保存需要 STATE_BACKEND=redis")
	}
	if len(in.Routes) == 0 || len(in.Routes) > 48 {
		return errors.New("请配置 1 至 48 条路由")
	}
	c, e := s.load(ctx)
	if e != nil {
		return e
	}
	if in.Version != s.version(c) {
		return ErrConflict
	}
	seen := map[translator.Route]bool{}
	active := false
	for _, r := range in.Routes {
		if _, err := s.build(c, r); err != nil || strings.TrimSpace(r.Model) != r.Model {
			return errors.New("无效的渠道或模型")
		}
		if !r.Disabled {
			active = true
		}
		r.Disabled = false
		if seen[r] {
			return errors.New("同一渠道不能重复添加相同模型")
		}
		seen[r] = true
	}
	if !active {
		return errors.New("至少启用一个模型")
	}
	c.Routes = in.Routes
	return s.persist(ctx, c)
}
func (s *TranslationService) Probe(ctx context.Context, r translator.Route, prompt string) (Health, error) {
	v, err := s.Prompt(ctx, prompt)
	if err != nil {
		return Health{}, err
	}
	prompt = v.Template
	r.Disabled = false
	c, e := s.load(ctx)
	if e != nil {
		return Health{}, e
	}
	t, e := s.build(c, r)
	if e != nil {
		return Health{}, errors.New("无效的渠道或模型")
	}
	_, h := s.attempt(ctx, r, t, requestID(), prompt, "Good morning", "en", "zh", 10*time.Second)
	return h, nil
}
