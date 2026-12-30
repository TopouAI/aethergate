package litellm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// ModelDock is one LiteLLM entry that matches every model name below the
// prefix. LiteLLM keeps it in its own database, encrypted with LITELLM_SALT_KEY.
const (
	modelDockEntry  = "modeldock"
	modelDockPrefix = "modeldock/"
)

// SetModelDock makes LiteLLM forward ModelDock models to this address with this
// key, starting with the next call. baseURL includes the /v1.
func (c *Client) SetModelDock(ctx context.Context, baseURL, key string) error {
	if c.baseURL == nil || c.masterKey == "" {
		return ErrNotConfigured
	}
	entry := map[string]any{
		"model_name": modelDockPrefix + "*",
		"litellm_params": map[string]any{
			// The only provider type that passes every field on unchanged. The
			// OpenAI and vLLM ones drop or rewrite fields by model name.
			"model":    "litellm_proxy/*",
			"api_base": baseURL,
			"api_key":  key,
			// Never billed, but LiteLLM would otherwise guess from the name.
			"input_cost_per_token": 0, "output_cost_per_token": 0,
			// One customer request is at most one ModelDock request, and one
			// failing model must not make LiteLLM pause all the others.
			"num_retries": 0, "max_retries": 0, "cooldown_time": 0,
		},
		"model_info": map[string]string{"id": modelDockEntry},
	}
	status, err := c.manage(ctx, http.MethodPatch, "/model/"+modelDockEntry+"/update", entry)
	if err == nil && status == http.StatusNotFound {
		status, err = c.manage(ctx, http.MethodPost, "/model/new", entry)
	}
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return &CallError{Status: status, Code: "entry_rejected"}
	}
	return nil
}

// manage calls an administrative route. The answer can repeat the key, so it is
// dropped unread.
func (c *Client) manage(ctx context.Context, method, path string, body any) (int, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return 0, fmt.Errorf("encode LiteLLM request: %w", err)
	}
	target := *c.baseURL
	target.Path += path
	request, err := http.NewRequestWithContext(ctx, method, target.String(), bytes.NewReader(encoded))
	if err != nil {
		return 0, &CallError{Code: "request_invalid"}
	}
	request.Header.Set("Authorization", "Bearer "+c.masterKey)
	request.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return 0, transportError(err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	return response.StatusCode, nil
}
