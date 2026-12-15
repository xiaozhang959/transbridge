package translator

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"transbridge/config"
)

// 模型标识结构
type ModelIdentifier struct {
	Provider string // 服务提供商
	Model    string // 模型名称
	APIURL   string // 模型服务地址
}

func (m ModelIdentifier) String() string {
	return fmt.Sprintf("%s/%s", m.Provider, m.Model)
}

// ModelManager is an immutable catalog. A channel is a configured endpoint,
// not merely a protocol name. Keys and URLs never come from an admin request.
type ModelManager struct {
	providers   []config.ProviderConfig
	initial     []Route
	Fingerprint string
}
type Route struct {
	Channel  int
	Model    string
	Disabled bool
}

func NewModelManager(providers []config.ProviderConfig) (*ModelManager, error) {
	mm := &ModelManager{providers: providers}
	digest := sha256.New()
	for i, p := range providers {
		if p.Provider != "openai" && p.Provider != "ollama" {
			return nil, fmt.Errorf("unsupported provider: %s", p.Provider)
		}
		json.NewEncoder(digest).Encode([]any{p.Provider, p.APIURL, p.Models, p.IsDefault})
		for _, m := range p.Models {
			if strings.TrimSpace(m.Name) == "" {
				continue
			}
			mm.initial = append(mm.initial, Route{Channel: i, Model: m.Name, Disabled: m.Weight < 0})
		}
	}
	mm.Fingerprint = fmt.Sprintf("%x", digest.Sum(nil)[:12])
	sort.SliceStable(mm.initial, func(i, j int) bool {
		a, b := mm.initial[i], mm.initial[j]
		pa, pb := providers[a.Channel], providers[b.Channel]
		if pa.IsDefault != pb.IsDefault {
			return pa.IsDefault
		}
		return mm.params(a).Weight > mm.params(b).Weight
	})
	if len(mm.initial) == 0 {
		return nil, errors.New("no translation models")
	}
	return mm, nil
}
func (mm *ModelManager) params(r Route) config.ModelConfig {
	p := mm.providers[r.Channel]
	for _, m := range p.Models {
		if m.Name == r.Model {
			return m
		}
	}
	return config.ModelConfig{Name: r.Model}
}
func (mm *ModelManager) Initial() []Route { return append([]Route(nil), mm.initial...) }
func (mm *ModelManager) Channels() []string {
	var out []string
	for i, p := range mm.providers {
		out = append(out, fmt.Sprintf("%02d · %s", i+1, p.Provider))
	}
	return out
}
func (mm *ModelManager) Build(r Route) (Translator, error) {
	if r.Channel < 0 || r.Channel >= len(mm.providers) || strings.TrimSpace(r.Model) == "" || len(r.Model) > 256 || strings.ContainsAny(r.Model, "\r\n\x00") {
		return nil, errors.New("invalid route")
	}
	p := mm.providers[r.Channel]
	m := mm.params(r)
	timeout := p.Timeout
	if m.Timeout != nil {
		timeout = *m.Timeout
	}
	if p.Provider == "openai" {
		return NewOpenAITranslator(p.Provider, p.APIURL, p.APIKey, r.Model, timeout, m.MaxTokens, m.Temperature, m.TopP), nil
	}
	return NewOllamaTranslator(p.APIURL, r.Model, timeout), nil
}
func (mm *ModelManager) GetModel(provider, model string) (Translator, error) {
	for _, r := range mm.initial {
		if !r.Disabled && r.Model == model && (provider == "" || provider == mm.providers[r.Channel].Provider) {
			return mm.Build(r)
		}
	}
	return nil, errors.New("model not configured")
}
func (mm *ModelManager) ListModels() []ModelIdentifier {
	var out []ModelIdentifier
	for _, r := range mm.initial {
		if !r.Disabled {
			p := mm.providers[r.Channel]
			out = append(out, ModelIdentifier{Provider: p.Provider, Model: r.Model, APIURL: p.APIURL})
		}
	}
	return out
}
func (mm *ModelManager) GetModelsByProvider(provider string) []string {
	var out []string
	for _, id := range mm.ListModels() {
		if id.Provider == provider {
			out = append(out, id.Model)
		}
	}
	return out
}
