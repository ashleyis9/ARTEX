package knowledge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// oaClient is the minimal OpenAI-compatible chat-completions caller needed by
// the MultiQuery query-expansion step (ported from Tigga's internal/openai).
type oaClient struct {
	baseURL string
	apiKey  string
	httpc   *http.Client
}

func newOAClient(cfg *OpenAIConfig, httpc *http.Client) *oaClient {
	if httpc == nil {
		httpc = &http.Client{Timeout: 120 * time.Second}
	}
	base := ""
	key := ""
	if cfg != nil {
		base = strings.TrimSuffix(strings.TrimSpace(cfg.BaseURL), "/")
		key = strings.TrimSpace(cfg.APIKey)
	}
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	return &oaClient{baseURL: base, apiKey: key, httpc: httpc}
}

func (c *oaClient) ChatCompletion(ctx context.Context, payload any, out any) error {
	if c == nil {
		return fmt.Errorf("openai client is not initialized")
	}
	if c.apiKey == "" {
		return fmt.Errorf("openai api key is empty")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	resp, err := c.httpc.Do(req)
	if err != nil {
		return fmt.Errorf("call api: %w", err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("api error: status=%d body=%s", resp.StatusCode, buf.String())
	}
	if out != nil {
		if err := json.Unmarshal(buf.Bytes(), out); err != nil {
			return fmt.Errorf("unmarshal response: %w", err)
		}
	}
	return nil
}
