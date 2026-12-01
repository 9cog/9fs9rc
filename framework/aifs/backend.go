package aifs

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ErrNoBackend is returned when a session is asked something and the server
// has no LLM backend configured.
var ErrNoBackend = errors.New("no LLM backend configured")

// Completer produces the assistant's reply to a conversation.
type Completer interface {
	Complete(ctx context.Context, model string, msgs []Message) (string, error)
}

// HTTPBackend talks to an OpenAI-compatible chat completions API. It is
// meant to point at `aichat --serve`, which fronts every provider aichat
// supports, so the framework needs no provider clients of its own.
type HTTPBackend struct {
	BaseURL string // e.g. http://127.0.0.1:8000/v1
	APIKey  string // optional bearer token
	Client  *http.Client
}

// NewHTTPBackend creates a backend for the given base URL.
func NewHTTPBackend(baseURL, apiKey string) *HTTPBackend {
	return &HTTPBackend{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		Client:  &http.Client{Timeout: 10 * time.Minute},
	}
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (b *HTTPBackend) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, b.BaseURL+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if b.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+b.APIKey)
	}
	resp, err := b.Client.Do(req)
	if err != nil {
		return fmt.Errorf("backend: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("backend: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return fmt.Errorf("backend: %s: %s", resp.Status, msg)
	}
	return json.Unmarshal(data, out)
}

// Complete implements Completer.
func (b *HTTPBackend) Complete(ctx context.Context, model string, msgs []Message) (string, error) {
	req := struct {
		Model    string        `json:"model"`
		Messages []chatMessage `json:"messages"`
		Stream   bool          `json:"stream"`
	}{Model: model}
	for _, m := range msgs {
		req.Messages = append(req.Messages, chatMessage{Role: m.Role, Content: m.Content})
	}
	var resp struct {
		Choices []struct {
			Message chatMessage `json:"message"`
		} `json:"choices"`
	}
	if err := b.do(ctx, http.MethodPost, "/chat/completions", req, &resp); err != nil {
		return "", err
	}
	if len(resp.Choices) == 0 {
		return "", errors.New("backend: response has no choices")
	}
	return resp.Choices[0].Message.Content, nil
}

// CompleteStream implements StreamCompleter using server-sent events. A
// backend that ignores the stream request and answers with plain JSON is
// handled too.
func (b *HTTPBackend) CompleteStream(ctx context.Context, model string, msgs []Message, emit func(string)) (string, error) {
	payload := struct {
		Model    string        `json:"model"`
		Messages []chatMessage `json:"messages"`
		Stream   bool          `json:"stream"`
	}{Model: model, Stream: true}
	for _, m := range msgs {
		payload.Messages = append(payload.Messages, chatMessage{Role: m.Role, Content: m.Content})
	}
	buf, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.BaseURL+"/chat/completions", bytes.NewReader(buf))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if b.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+b.APIKey)
	}
	resp, err := b.Client.Do(req)
	if err != nil {
		return "", fmt.Errorf("backend: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		msg := strings.TrimSpace(string(data))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return "", fmt.Errorf("backend: %s: %s", resp.Status, msg)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		var whole struct {
			Choices []struct {
				Message chatMessage `json:"message"`
			} `json:"choices"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&whole); err != nil {
			return "", fmt.Errorf("backend: %w", err)
		}
		if len(whole.Choices) == 0 {
			return "", errors.New("backend: response has no choices")
		}
		emit(whole.Choices[0].Message.Content)
		return whole.Choices[0].Message.Content, nil
	}

	var reply strings.Builder
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	finished := false
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue // blank separators, comments, other SSE fields
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			finished = true
			break
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return "", fmt.Errorf("backend: bad stream event: %w", err)
		}
		if chunk.Error != nil {
			return "", fmt.Errorf("backend: %s", chunk.Error.Message)
		}
		for _, c := range chunk.Choices {
			if c.Delta.Content != "" {
				reply.WriteString(c.Delta.Content)
				emit(c.Delta.Content)
			}
			if c.FinishReason != nil {
				finished = true
			}
		}
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("backend: stream interrupted: %w", err)
	}
	// A connection that drops mid-reply ends the body without an error;
	// without a finish marker the reply is incomplete and must not be
	// recorded as if it were whole.
	if !finished {
		return "", errors.New("backend: stream ended before the reply was complete")
	}
	return reply.String(), nil
}

// ListModels returns the models the backend serves.
func (b *HTTPBackend) ListModels(ctx context.Context) ([]ModelConfig, error) {
	var resp struct {
		Data []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"data"`
	}
	if err := b.do(ctx, http.MethodGet, "/models", nil, &resp); err != nil {
		return nil, err
	}
	models := make([]ModelConfig, 0, len(resp.Data))
	for _, m := range resp.Data {
		provider, _, _ := strings.Cut(m.ID, ":")
		models = append(models, ModelConfig{Name: m.ID, Provider: provider, Type: m.Type})
	}
	return models, nil
}

// Embed implements Embedder.
func (b *HTTPBackend) Embed(ctx context.Context, model string, inputs []string) ([][]float32, error) {
	req := struct {
		Model string   `json:"model"`
		Input []string `json:"input"`
	}{Model: model, Input: inputs}
	var resp struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := b.do(ctx, http.MethodPost, "/embeddings", req, &resp); err != nil {
		return nil, err
	}
	vecs := make([][]float32, len(resp.Data))
	for i, d := range resp.Data {
		vecs[i] = d.Embedding
	}
	return vecs, nil
}
