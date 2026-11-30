package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

var (
	ErrInvalidRequest  = errors.New("invalid LLM request")
	ErrInvalidResponse = errors.New("invalid LLM response")
	ErrTruncated       = errors.New("truncated LLM output")
	ErrUpstream        = errors.New("LLM upstream failure")
	ErrNotConfigured   = errors.New("LLM API key is missing")
)

const (
	FinishStop          = "stop"
	FinishToolCalls     = "tool_calls"
	FinishLength        = "length"
	FinishContentFilter = "content_filter"
)

func NewSystemMessage(content string) json.RawMessage {
	return newMessage("system", "", content)
}

func NewUserMessage(content string) json.RawMessage {
	return newMessage("user", "", content)
}

func NewToolMessage(callID, content string) json.RawMessage {
	return newMessage("tool", callID, content)
}

func newMessage(role, callID, content string) json.RawMessage {
	raw, _ := json.Marshal(struct {
		Role       string `json:"role"`
		ToolCallID string `json:"tool_call_id,omitempty"`
		Content    string `json:"content"`
	}{role, callID, content})
	return raw
}

type Request struct {
	Model          string                     `json:"model,omitempty"`
	Messages       []json.RawMessage          `json:"messages"`
	Tools          []Tool                     `json:"tools,omitempty"`
	ToolChoice     json.RawMessage            `json:"tool_choice,omitempty"`
	ResponseFormat *ResponseFormat            `json:"response_format,omitempty"`
	Stream         bool                       `json:"stream"`
	ExtraBody      map[string]json.RawMessage `json:"extra_body,omitempty"`
}

type Tool struct {
	Type     string   `json:"type"`
	Function Function `json:"function"`
}

type Function struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
}

type ResponseFormat struct {
	Type string `json:"type"`
}

func (f ResponseFormat) Valid() bool {
	return f.Type == "text" || f.Type == "json_object"
}

type Result struct {
	Model   string          `json:"model,omitempty"`
	Choices []Choice        `json:"choices"`
	Usage   json.RawMessage `json:"usage,omitempty"`
}

type Choice struct {
	Index        int             `json:"index"`
	Message      json.RawMessage `json:"message"`
	FinishReason string          `json:"finish_reason"`
}

type AssistantMessage struct {
	Role             string     `json:"role"`
	Content          *string    `json:"content"`
	ReasoningContent *string    `json:"reasoning_content"`
	ToolCalls        []ToolCall `json:"tool_calls"`
}

type ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func (c Choice) Assistant() (AssistantMessage, error) {
	var message AssistantMessage
	if err := json.Unmarshal(c.Message, &message); err != nil || message.Role != "assistant" {
		return AssistantMessage{}, fmt.Errorf("%w: expected an assistant message", ErrInvalidResponse)
	}
	if c.FinishReason == FinishToolCalls && len(message.ToolCalls) == 0 {
		return AssistantMessage{}, fmt.Errorf("%w: missing tool calls", ErrInvalidResponse)
	}
	if len(message.ToolCalls) > 0 {
		if c.FinishReason != "" && c.FinishReason != FinishToolCalls {
			return AssistantMessage{}, fmt.Errorf("%w: unexpected tool calls with finish_reason %q", ErrInvalidResponse, c.FinishReason)
		}
		ids := make(map[string]bool, len(message.ToolCalls))
		for _, call := range message.ToolCalls {
			if call.ID == "" || call.Type != "function" || call.Function.Name == "" || ids[call.ID] {
				return AssistantMessage{}, fmt.Errorf("%w: incomplete tool call or duplicate ID", ErrInvalidResponse)
			}
			ids[call.ID] = true
		}
	}
	return message, nil
}

func ValidateModel(model string) error {
	if model != "" && strings.TrimSpace(model) == "" {
		return fmt.Errorf("%w: model must not contain only whitespace", ErrInvalidRequest)
	}
	return nil
}

func ValidJSONObject(raw []byte) bool {
	raw = bytes.TrimLeft(raw, " \t\r\n")
	return len(raw) > 0 && raw[0] == '{' && utf8.Valid(raw) && json.Valid(raw)
}

func ValidateExtraBody(extra map[string]json.RawMessage) error {
	for key, value := range extra {
		switch key {
		case "model", "messages", "stream", "tools", "tool_choice", "response_format", "extra_body":
			return fmt.Errorf("%w: extra_body conflicts with %q", ErrInvalidRequest, key)
		}
		if !utf8.Valid(value) || !json.Valid(value) {
			return fmt.Errorf("%w: invalid JSON for extra_body field %q", ErrInvalidRequest, key)
		}
	}
	return nil
}

func (r Request) body(defaultModel string) ([]byte, error) {
	if r.Stream {
		return nil, fmt.Errorf("%w: stream must be false", ErrInvalidRequest)
	}
	if len(r.Messages) == 0 {
		return nil, fmt.Errorf("%w: messages must not be empty", ErrInvalidRequest)
	}
	for _, raw := range r.Messages {
		var message struct {
			Role       string `json:"role"`
			ToolCallID string `json:"tool_call_id"`
		}
		if err := json.Unmarshal(raw, &message); err != nil || message.Role == "" {
			return nil, fmt.Errorf("%w: each message needs a role", ErrInvalidRequest)
		}
		if message.Role == "tool" && message.ToolCallID == "" {
			return nil, fmt.Errorf("%w: a tool result needs a tool_call_id", ErrInvalidRequest)
		}
	}
	names := make(map[string]bool, len(r.Tools))
	for _, tool := range r.Tools {
		if tool.Type != "function" || strings.TrimSpace(tool.Function.Name) == "" {
			return nil, fmt.Errorf("%w: expected a named function tool", ErrInvalidRequest)
		}
		if names[tool.Function.Name] {
			return nil, fmt.Errorf("%w: duplicate function %q", ErrInvalidRequest, tool.Function.Name)
		}
		names[tool.Function.Name] = true
		if params := tool.Function.Parameters; len(params) > 0 && !ValidJSONObject(params) {
			return nil, fmt.Errorf("%w: parameters must be a JSON object", ErrInvalidRequest)
		}
	}
	if len(r.Tools) == 0 && r.ToolChoice != nil {
		var choice string
		if err := json.Unmarshal(r.ToolChoice, &choice); err != nil || choice != "none" {
			return nil, fmt.Errorf("%w: tool_choice requires tools", ErrInvalidRequest)
		}
	}
	if r.ResponseFormat != nil && !r.ResponseFormat.Valid() {
		return nil, fmt.Errorf("%w: unsupported response format", ErrInvalidRequest)
	}
	if err := ValidateExtraBody(r.ExtraBody); err != nil {
		return nil, err
	}
	if r.Model == "" {
		r.Model = defaultModel
	}
	if err := ValidateModel(r.Model); err != nil {
		return nil, err
	}
	body := map[string]any{"model": r.Model, "messages": r.Messages, "stream": false}
	if len(r.Tools) != 0 {
		body["tools"] = r.Tools
	}
	if r.ToolChoice != nil {
		body["tool_choice"] = r.ToolChoice
	}
	if r.ResponseFormat != nil {
		body["response_format"] = r.ResponseFormat
	}
	for key, value := range r.ExtraBody {
		body[key] = value
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	return data, nil
}

func (r Result) validate(format *ResponseFormat) error {
	if len(r.Choices) == 0 {
		return fmt.Errorf("%w: empty choices", ErrInvalidResponse)
	}
	requiresObject := format != nil && format.Type == "json_object"
	for _, choice := range r.Choices {
		if requiresObject && choice.FinishReason == FinishLength {
			return fmt.Errorf("%w: %w", ErrInvalidResponse, ErrTruncated)
		}
		message, err := choice.Assistant()
		if err != nil {
			return err
		}
		if choice.FinishReason == "" {
			return fmt.Errorf("%w: missing finish_reason", ErrInvalidResponse)
		}
		if !requiresObject || choice.FinishReason == FinishToolCalls {
			continue
		}
		if choice.FinishReason != FinishStop || message.Content == nil {
			return fmt.Errorf("%w: incomplete JSON output (%s)", ErrInvalidResponse, choice.FinishReason)
		}
		if !ValidJSONObject([]byte(*message.Content)) {
			return fmt.Errorf("%w: expected one complete JSON object", ErrInvalidResponse)
		}
	}
	return nil
}
