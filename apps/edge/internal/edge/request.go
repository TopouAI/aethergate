package edge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/topoai/aethergate/internal/ledger"
)

// passthrough lists the only fields a customer may set. An allowlist matters:
// the forwarding engine also accepts control fields such as api_base,
// api_key and fallbacks that would redirect traffic or change its cost.
var passthrough = map[string]bool{
	"messages": true, "temperature": true, "top_p": true, "top_k": true, "min_p": true, "seed": true, "stop": true,
	"presence_penalty": true, "frequency_penalty": true, "repetition_penalty": true, "logit_bias": true,
	"logprobs": true, "top_logprobs": true, "response_format": true, "tools": true, "tool_choice": true,
	"parallel_tool_calls": true, "reasoning_effort": true, "thinking": true, "chat_template_kwargs": true,
	"max_tokens": true, "max_completion_tokens": true, "n": true,
}

type chatRequest struct {
	fields       map[string]json.RawMessage
	model        string
	stream       bool
	includeUsage bool
	maxTokens    *int64
	choices      int64
	bytes        int64
	messages     int64
}

func parseChat(body []byte) (*chatRequest, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil || raw == nil {
		return nil, errors.New("The request body must be a JSON object.")
	}
	request := &chatRequest{fields: map[string]json.RawMessage{}, choices: 1, bytes: int64(len(body))}
	for name, value := range raw {
		if bytes.Equal(value, []byte("null")) {
			continue
		}
		var err error
		switch name {
		case "model":
			err = json.Unmarshal(value, &request.model)
		case "stream":
			err = json.Unmarshal(value, &request.stream)
		case "stream_options":
			var options struct {
				IncludeUsage bool `json:"include_usage"`
			}
			err = json.Unmarshal(value, &options)
			request.includeUsage = options.IncludeUsage
		case "user", "metadata", "store", "service_tier":
			// Accepted for SDK compatibility, deliberately not forwarded.
		default:
			if !passthrough[name] {
				return nil, fmt.Errorf("The parameter %q is not supported.", name)
			}
			request.fields[name] = value
		}
		if err != nil {
			return nil, fmt.Errorf("The parameter %q has the wrong type.", name)
		}
	}
	if request.model == "" {
		return nil, errors.New("The parameter \"model\" is required.")
	}
	var messages []struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(request.fields["messages"], &messages); err != nil || len(messages) == 0 {
		return nil, errors.New("The parameter \"messages\" must be a non-empty array.")
	}
	request.messages = int64(len(messages))
	for _, message := range messages {
		if bytes.HasPrefix(bytes.TrimSpace(message.Content), []byte("[")) {
			var parts []struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(message.Content, &parts); err != nil {
				return nil, errors.New("Message content must be text or an array of text parts.")
			}
			for _, part := range parts {
				// The cost of images or audio cannot be bounded from their size yet.
				if part.Type != "text" {
					return nil, errors.New("Only text message content is supported.")
				}
			}
		}
	}
	for _, name := range []string{"max_tokens", "max_completion_tokens"} {
		if value, ok := request.fields[name]; ok {
			var tokens int64
			if json.Unmarshal(value, &tokens) != nil || tokens <= 0 {
				return nil, fmt.Errorf("The parameter %q must be a positive integer.", name)
			}
			if request.maxTokens != nil {
				return nil, errors.New("Set only one of max_tokens and max_completion_tokens.")
			}
			request.maxTokens = &tokens
		}
	}
	if value, ok := request.fields["n"]; ok {
		if json.Unmarshal(value, &request.choices) != nil || request.choices < 1 || request.choices > 8 {
			return nil, errors.New("The parameter \"n\" must be between 1 and 8.")
		}
	}
	return request, nil
}

// limits returns upper bounds on billable tokens and pins the output bound on
// the forwarded request, so the model cannot exceed what was held.
func (r *chatRequest) limits(model ledger.Model) (input, output int64, err error) {
	output = model.MaxOutputTokens
	if r.maxTokens != nil {
		if *r.maxTokens > model.MaxOutputTokens {
			return 0, 0, fmt.Errorf("This model can output at most %d tokens.", model.MaxOutputTokens)
		}
		output = *r.maxTokens
	} else {
		r.fields["max_tokens"], _ = json.Marshal(output)
	}
	// A token covers at least one byte of the request, plus the chat template.
	input = r.bytes + 64 + 32*r.messages
	if len(r.fields["tools"]) > 0 {
		input += 2048
	}
	return min(input, model.ContextWindow), output * r.choices, nil
}
