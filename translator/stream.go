package translator

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

type streamKey struct{}

func WithStream(ctx context.Context, fn func(string)) context.Context {
	return context.WithValue(ctx, streamKey{}, fn)
}
func streamSink(ctx context.Context) func(string) {
	fn, _ := ctx.Value(streamKey{}).(func(string))
	return fn
}

// Only publish translation deltas, never reasoning or raw upstream errors.
func readStream(body io.Reader, ollama bool, emit func(string)) (string, error) {
	scan := bufio.NewScanner(io.LimitReader(body, 4<<20))
	scan.Buffer(make([]byte, 4096), 1<<20)
	var result strings.Builder
	for scan.Scan() {
		line := strings.TrimSpace(scan.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !ollama {
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			line = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if line == "[DONE]" {
				return result.String(), nil
			}
		}
		var v struct {
			Error   json.RawMessage
			Message Message
			Done    bool
			Choices []struct {
				Delta   Message
				Message Message
				Finish  string `json:"finish_reason"`
			}
		}
		if err := json.Unmarshal([]byte(line), &v); err != nil || len(v.Error) > 0 && string(v.Error) != "null" {
			return "", errors.New("invalid stream")
		}
		var piece string
		done := false
		if ollama {
			piece = v.Message.Content
			done = v.Done
		} else if len(v.Choices) > 0 {
			c := v.Choices[0]
			piece = c.Delta.Content
			if c.Message.Content != "" {
				piece = c.Message.Content
				done = true
			}
			if c.Finish == "stop" {
				done = true
			} else if c.Finish != "" {
				return "", errors.New("incomplete translation")
			}
		}
		if piece != "" {
			result.WriteString(piece)
			emit(result.String())
		}
		if done {
			return result.String(), nil
		}
	}
	if err := scan.Err(); err != nil {
		return "", err
	}
	return "", io.ErrUnexpectedEOF
}
