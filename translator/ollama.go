package translator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
	"transbridge/internal/utils"
)

// OllamaTranslator 实现 Ollama 的翻译器
type OllamaTranslator struct {
	apiURL     string
	model      string
	timeout    time.Duration
	httpClient *http.Client
}

// OllamaRequest 定义 Ollama API 请求结构
type OllamaRequest struct {
	Model    string    `json:"model"`
	Messages []Message `json:"messages"`
	Stream   bool      `json:"stream"`
}

// OllamaResponse 定义 Ollama API 响应结构
type OllamaResponse struct {
	Model     string  `json:"model"`
	CreatedAt string  `json:"created_at"`
	Message   Message `json:"message"`
	Done      bool    `json:"done"`
}

// Message 定义消息结构
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// NewOllamaTranslator 创建新的 Ollama 翻译器实例
func NewOllamaTranslator(apiURL, model string, timeout int) *OllamaTranslator {
	return &OllamaTranslator{
		apiURL:     apiURL,
		model:      model,
		timeout:    time.Duration(timeout) * time.Second,
		httpClient: &http.Client{Timeout: time.Duration(timeout) * time.Second},
	}
}

// Translate 实现翻译接口
func (t *OllamaTranslator) Translate(promptTemplate, text, sourceLang, targetLang string) (string, error) {
	return t.TranslateWithContext(context.Background(), promptTemplate, text, sourceLang, targetLang)
}
func (t *OllamaTranslator) TranslateWithContext(ctx context.Context, promptTemplate, text, sourceLang, targetLang string) (string, error) {
	slang, _ := utils.GetLanguageName(sourceLang)
	tlang, _ := utils.GetLanguageName(targetLang)

	prompt, err := utils.ApplyPromptTemplate(promptTemplate, text, slang, tlang)
	if err != nil {
		log.Println(err)
		return "", err
	}

	reqBody := OllamaRequest{
		Model: t.model,
		Messages: []Message{
			{
				Role:    "user",
				Content: prompt,
			},
		},
		Stream: streamSink(ctx) != nil,
	}

	jsonData, errVar := json.Marshal(reqBody)
	if errVar != nil {
		return "", fmt.Errorf("failed to marshal request: %w", errVar)
	}

	req, errVar := http.NewRequestWithContext(ctx, "POST", t.apiURL, bytes.NewBuffer(jsonData))
	if errVar != nil {
		return "", fmt.Errorf("failed to create request: %w", errVar)
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := t.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", StatusError(resp.StatusCode)
	}

	if emit := streamSink(ctx); emit != nil && strings.Contains(resp.Header.Get("Content-Type"), "ndjson") {
		return readStream(resp.Body, true, emit)
	}
	var ollamaResp OllamaResponse
	if err := json.NewDecoder(resp.Body).Decode(&ollamaResp); err != nil {
		return "", fmt.Errorf("failed to decode response: %w", err)
	}

	return ollamaResp.Message.Content, nil
}

// GetAPIURL 返回 API URL
func (t *OllamaTranslator) GetAPIURL() string {
	return t.apiURL
}

// GetModel 返回模型名称
func (t *OllamaTranslator) GetModel() string {
	return t.model
}

// GetProvider 返回提供商名称
func (t *OllamaTranslator) GetProvider() string {
	return "ollama"
}

func (t *OllamaTranslator) Close() error {
	return nil
}
