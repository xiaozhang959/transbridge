package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"transbridge/cache"
	"transbridge/config"
	"unicode/utf8"
)

type PromptView struct{ Template, Default, Version string }
type PromptChange struct{ Template, Version string }
type promptRecord struct{ Text, Revision string }

func (s *TranslationService) promptRecord(ctx context.Context, fallback string) (PromptView, string, error) {
	v := PromptView{Template: fallback, Default: config.DefaultPrompt()}
	var raw string
	if db := s.pool.store; db != nil {
		data, e := db.Get(ctx, s.key()+":prompt:v1")
		if e == nil {
			var r promptRecord
			if json.Unmarshal([]byte(data), &r) != nil || strings.TrimSpace(r.Text) == "" {
				return v, "", errStore
			}
			raw = data
			v.Template = r.Text
		} else if !errors.Is(e, cache.ErrCacheMiss) {
			return v, "", errStore
		}
	}
	v.Version = fmt.Sprintf("%x", sha256.Sum256([]byte(raw+"\x00"+v.Template)))
	return v, raw, nil
}
func (s *TranslationService) Prompt(ctx context.Context, fallback string) (PromptView, error) {
	v, _, e := s.promptRecord(ctx, fallback)
	return v, e
}
func (s *TranslationService) SavePrompt(ctx context.Context, fallback string, in PromptChange) (PromptView, error) {
	if s.pool.store == nil {
		return PromptView{}, errors.New("请先配置 Redis")
	}
	if strings.TrimSpace(in.Template) == "" || !utf8.ValidString(in.Template) || utf8.RuneCountInString(in.Template) > 8000 || strings.ContainsRune(in.Template, 0) {
		return PromptView{}, errors.New("提示词不能为空，最多 8000 字")
	}
	v, raw, err := s.promptRecord(ctx, fallback)
	if err != nil {
		return v, err
	}
	if in.Version != v.Version {
		return v, ErrConflict
	}
	next, _ := json.Marshal(promptRecord{Text: in.Template, Revision: requestID()})
	ok, e := s.pool.store.CompareAndSet(ctx, s.key()+":prompt:v1", "", raw, string(next))
	if e != nil {
		return v, errStore
	}
	if !ok {
		return v, ErrConflict
	}
	return s.Prompt(ctx, fallback)
}
