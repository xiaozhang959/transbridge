package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"
	"transbridge/cache"
	"transbridge/internal/utils"
	"transbridge/logger"
	"transbridge/translator"
)

// TranslationService 封装翻译服务的所有操作
type TranslationService struct {
	modelManager *translator.ModelManager
	pool         router
	cache        cache.Cache
	logger       *logger.TranslationLogger // 新增日志记录器
}

type contextTranslator interface {
	TranslateWithContext(ctx context.Context, promptTemplate, text, sourceLang, targetLang string) (string, error)
}

// TranslateRequest 翻译请求参数
type TranslateRequest struct {
	Text       string
	SourceLang string
	TargetLang string
	Provider   string // 可选，指定服务提供商
	Model      string // 可选，指定模型
}

// NewTranslationService 创建翻译服务实例
func NewTranslationService(modelManager *translator.ModelManager, cache cache.Cache, translLogger *logger.TranslationLogger) *TranslationService {
	return &TranslationService{
		modelManager: modelManager,
		cache:        cache,
		logger:       translLogger,
	}
}

// Translate 处理翻译请求，自动处理缓存逻辑
func (s *TranslationService) Translate(ctx context.Context, provider, model, promptTemplate, text, sourceLang, targetLang string) (string, error) {
	if text == "" {
		return "", fmt.Errorf("text is required")
	}
	if targetLang == "" {
		return "", fmt.Errorf("target language is required")
	}

	startTime := time.Now()
	ctx, cancel := context.WithTimeout(ctx, 24*time.Second)
	defer cancel()
	catalog, err := s.load(ctx)
	if err != nil {
		return "", err
	}
	if s.pool.store != nil {
		v, e := s.Prompt(ctx, promptTemplate)
		if e != nil {
			return "", e
		}
		promptTemplate = v.Template
	}
	var cacheKey string
	if s.cache != nil {
		identity, _ := json.Marshal([]any{s.version(catalog), provider, model, promptTemplate, text})
		cacheKey = utils.GenerateCacheKey(string(identity), sourceLang, targetLang)
		if data, e := s.cache.Get(ctx, cacheKey); e == nil {
			var entry cache.CacheEntry
			if json.Unmarshal([]byte(data), &entry) == nil && strings.TrimSpace(entry.Translation) != "" {
				s.logTranslation(text, entry.Translation, sourceLang, targetLang, entry.APIURL, entry.Provider, entry.Model, cacheKey, true, time.Since(startTime).Milliseconds())
				return entry.Translation, nil
			}
		}
	}
	translation, usedTranslator, err := s.route(ctx, catalog, provider, model, promptTemplate, text, sourceLang, targetLang)
	if err != nil {
		return "", err
	}

	// 4. 缓存成功的翻译结果（包含模型信息）
	if s.cache != nil {
		cacheEntry := cache.CacheEntry{
			Translation: translation,
			Provider:    usedTranslator.GetProvider(),
			APIURL:      usedTranslator.GetAPIURL(),
			Model:       usedTranslator.GetModel(),
		}

		// 序列化缓存条目
		cacheData, err := json.Marshal(cacheEntry)
		if err == nil {
			// Reuse the configuration-scoped key.
			// 让底层缓存实现使用其默认 TTL（传 0）或永久（由实现决定）
			if err := s.cache.Set(ctx, cacheKey, string(cacheData), 0); err != nil {
				log.Printf("Failed to cache translation: %v", err)
			}
		}
	}

	// 记录翻译
	s.logTranslation(text, translation, sourceLang, targetLang, usedTranslator.GetAPIURL(), usedTranslator.GetProvider(), usedTranslator.GetModel(), cacheKey, false, time.Since(startTime).Milliseconds())

	return translation, nil
}

func translateWithContext(ctx context.Context, usedTranslator translator.Translator, promptTemplate, text, sourceLang, targetLang string) (string, error) {
	if ctxTranslator, ok := usedTranslator.(contextTranslator); ok {
		return ctxTranslator.TranslateWithContext(ctx, promptTemplate, text, sourceLang, targetLang)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return usedTranslator.Translate(promptTemplate, text, sourceLang, targetLang)
}

// GetAvailableModels 获取所有可用的翻译模型
func (s *TranslationService) GetAvailableModels() []translator.ModelIdentifier {
	return s.modelManager.ListModels()
}

// GetProviderModels 获取指定提供商的所有可用模型
func (s *TranslationService) GetProviderModels(provider string) []string {
	return s.modelManager.GetModelsByProvider(provider)
}

// BatchTranslate 批量翻译
func (s *TranslationService) BatchTranslate(ctx context.Context, promptTemplate string, requests []TranslateRequest) []struct {
	Text  string
	Error error
} {
	results := make([]struct {
		Text  string
		Error error
	}, len(requests))

	for i, req := range requests {
		translation, err := s.Translate(ctx, req.Provider, req.Model, promptTemplate, req.Text, req.SourceLang, req.TargetLang)
		results[i] = struct {
			Text  string
			Error error
		}{
			Text:  translation,
			Error: err,
		}
	}

	return results
}

// logTranslation 记录翻译日志
func (s *TranslationService) logTranslation(sourceText, targetText, sourceLang, targetLang, apiURL, provider, model string, cacheKey string, cacheHit bool, processTimeMs int64) {
	if s.logger == nil {
		return
	}

	record := logger.TranslationRecord{
		SourceText:  sourceText,
		TargetText:  targetText,
		SourceLang:  sourceLang,
		TargetLang:  targetLang,
		APIURL:      apiURL,
		Provider:    provider,
		Model:       model,
		CacheKey:    cacheKey,
		CacheHit:    cacheHit,
		ProcessTime: float64(processTimeMs),
	}

	if err := s.logger.LogTranslation(record); err != nil {
		log.Printf("Failed to log translation: %v", err)
	}
}

// ValidateLanguage 检查语言代码是否有效
func (s *TranslationService) ValidateLanguage(lang string) bool {
	return utils.IsValidLanguageCode(lang)
}

// Close 关闭服务
func (s *TranslationService) Close() error {
	return nil
}
