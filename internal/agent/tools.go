package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"time-trading-server/internal/llm"
)

const readSkill = "read_skill"

var (
	ErrInvalidToolArgs   = errors.New("invalid tool arguments")
	ErrForbiddenToolCall = errors.New("tool unavailable in this scene")
	ErrForbiddenSkill    = errors.New("skill unavailable in this scene")
)

func ToolArguments(raw string) (map[string]json.RawMessage, error) {
	if !utf8.ValidString(raw) {
		return nil, ErrInvalidToolArgs
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	open, err := decoder.Token()
	if err != nil || open != json.Delim('{') {
		return nil, ErrInvalidToolArgs
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return nil, ErrInvalidToolArgs
		}
		if _, exists := fields[name]; exists {
			return nil, ErrInvalidToolArgs
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, ErrInvalidToolArgs
		}
		fields[name] = value
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return nil, ErrInvalidToolArgs
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, ErrInvalidToolArgs
	}
	return fields, nil
}

func skillArgument(raw string) (string, error) {
	fields, err := ToolArguments(raw)
	if err != nil || len(fields) != 1 {
		return "", ErrInvalidToolArgs
	}
	var id *string
	if err := json.Unmarshal(fields["id"], &id); err != nil || id == nil {
		return "", ErrInvalidToolArgs
	}
	return *id, nil
}

func currentTimeTool(now func() time.Time) registeredTool {
	return registeredTool{
		parameters: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		run: func(ctx context.Context, raw string) (json.RawMessage, error) {
			fields, err := ToolArguments(raw)
			if err != nil || len(fields) != 0 {
				return nil, ErrInvalidToolArgs
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return json.Marshal(map[string]string{"current_time": now().Format(time.RFC3339)})
		},
	}
}

func skillFunction(config skillToolConfig, ids []string) llm.Function {
	parameters, _ := json.Marshal(map[string]any{
		"type": "object", "additionalProperties": false,
		"properties": map[string]any{"id": map[string]any{"type": "string", "description": config.IDDescription, "enum": ids}},
		"required":   []string{"id"},
	})
	return llm.Function{Name: readSkill, Description: config.Description, Parameters: parameters}
}
