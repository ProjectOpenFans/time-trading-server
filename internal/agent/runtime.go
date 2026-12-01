package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"time-trading-server/internal/llm"
)

var (
	ErrInvalidRequest         = errors.New("invalid agent input")
	ErrAuthenticationRequired = errors.New("agent capability requires an authenticated user")
	ErrSceneNotFound          = errors.New("agent scene not found")
	ErrInvalidOutput          = errors.New("invalid agent output")
	ErrOutputTruncated        = errors.New("agent output truncated")
	ErrMaxStepsExceeded       = errors.New("agent model call limit exceeded")
	ErrMaxToolCallsExceeded   = errors.New("agent tool call limit exceeded")
)

type Completer interface {
	Complete(context.Context, llm.Request) (llm.Result, error)
}

type Output struct {
	Type string          `json:"type"`
	Text string          `json:"text,omitempty"`
	JSON json.RawMessage `json:"json,omitempty"`
}

type ContractError struct {
	kind   error
	detail error
}

func (e *ContractError) Error() string { return e.detail.Error() }
func (e *ContractError) Unwrap() error { return e.kind }

type TraceEvent struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	ToolCallID string `json:"tool_call_id,omitempty"`
}

type RunResult struct {
	Output      Output            `json:"output"`
	NewMessages []json.RawMessage `json:"-"`
}

type Runtime struct {
	catalog *Catalog
	client  Completer
}

func NewRuntime(catalog *Catalog, client Completer) *Runtime {
	return &Runtime{catalog: catalog, client: client}
}

type turn struct {
	messages     []json.RawMessage
	loadedBefore map[string]bool
	loadedInTurn map[string]bool
	observe      func(Observation)
}

type Observation struct {
	Event     TraceEvent
	Arguments string
	Result    json.RawMessage
	Elapsed   time.Duration
	Err       error
}

func (t *turn) initialize(ctx context.Context, s *scene, reg *Registry, actor Actor) (map[string]json.RawMessage, error) {
	t.messages = append(t.messages, bytes.Clone(s.system))
	values := make(map[string]json.RawMessage, len(s.preloads))
	for _, name := range s.preloads {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		started := time.Now()
		value, status, err := reg.providers[name](ctx, actor)
		if t.observe != nil {
			event := TraceEvent{Kind: "preload", Name: name, Status: status}
			t.observe(Observation{Event: event, Result: value, Elapsed: time.Since(started), Err: err})
		}
		if err != nil {
			return nil, err
		}
		values[name] = value
	}
	return values, nil
}

func (r *Runtime) StartHistory(ctx context.Context, sceneID string, actor Actor) ([]json.RawMessage, error) {
	s, ok := r.catalog.scenes[sceneID]
	if !ok {
		return nil, ErrSceneNotFound
	}
	if s.userRequiredBy != "" && actor.UserID <= 0 {
		return nil, ErrAuthenticationRequired
	}
	var t turn
	values, err := t.initialize(ctx, s, r.catalog.reg, actor)
	if err != nil {
		return nil, err
	}
	if len(values) > 0 {
		raw, err := json.Marshal(map[string]any{"preloaded_context": values})
		if err != nil {
			return nil, err
		}
		t.messages = append(t.messages, llm.NewUserMessage(string(raw)))
	}
	return t.messages, nil
}

func (t *turn) start(ctx context.Context, s *scene, reg *Registry, actor Actor, input string) error {
	if len(t.messages) == 0 {
		values, err := t.initialize(ctx, s, reg, actor)
		if err != nil {
			return err
		}
		if len(values) > 0 {
			var message any = input
			if s.config.Input.Type == "object" {
				message = json.RawMessage(input)
			}
			raw, err := json.Marshal(struct {
				Context map[string]json.RawMessage `json:"preloaded_context"`
				Message any                        `json:"user_message"`
			}{values, message})
			if err != nil {
				return err
			}
			input = string(raw)
		}
	} else {
		for _, load := range pairedSkillLoads(t.messages) {
			t.loadedBefore[load.skillID] = true
		}
	}
	t.messages = append(t.messages, llm.NewUserMessage(input))
	return nil
}

func (t *turn) execute(ctx context.Context, s *scene, config skillToolConfig, actor Actor, call llm.ToolCall) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	name := call.Function.Name
	event := TraceEvent{Kind: "tool_call", Name: name, Status: "ok", ToolCallID: call.ID}
	var content json.RawMessage
	if t.observe != nil {
		started := time.Now()
		defer func() {
			t.observe(Observation{Event: event, Arguments: call.Function.Arguments, Result: content, Elapsed: time.Since(started), Err: err})
		}()
	}
	if name == readSkill && len(s.skills) > 0 {
		id, err := skillArgument(call.Function.Arguments)
		if err != nil {
			return err
		}
		skill, ok := s.skills[id]
		if !ok {
			return ErrForbiddenSkill
		}
		result := skillResult{SkillID: id, Status: "loaded", Content: skill.body}
		event.Kind, event.Name, event.Status = "skill_load", id, "loaded"
		switch {
		case t.loadedInTurn[id]:
			result = skillResult{SkillID: id, Status: "already_loaded", Message: config.AlreadyLoadedMessage}
			event.Kind, event.Status = "skill_reuse", "already_loaded"
		case t.loadedBefore[id]:
			event.Kind, event.Status = "skill_reload", "reloaded"
		}
		t.loadedInTurn[id] = true
		content = result.jsonContent()
	} else {
		tool, ok := s.functions[name]
		if !ok {
			return ErrForbiddenToolCall
		}
		content, err = tool.Run(ctx, actor, call.Function.Arguments)
		if err != nil {
			return err
		}
	}
	t.messages = append(t.messages, llm.NewToolMessage(call.ID, string(content)))
	return nil
}

func finalOutput(schema Schema, content *string) (Output, error) {
	if content == nil {
		return Output{}, ErrInvalidOutput
	}
	if schema.Type == "string" {
		if !utf8.ValidString(*content) || strings.TrimSpace(*content) == "" {
			return Output{}, ErrInvalidOutput
		}
		if err := withinLength("output", utf8.RuneCountInString(*content), schema.MinLength, schema.MaxLength); err != nil {
			return Output{}, &ContractError{ErrInvalidOutput, err}
		}
		return Output{Type: "text", Text: *content}, nil
	}
	raw, err := schema.normalize(json.RawMessage(*content), "output")
	if err != nil {
		return Output{}, &ContractError{ErrInvalidOutput, err}
	}
	return Output{Type: "json_object", JSON: raw}, nil
}

func (r *Runtime) Run(ctx context.Context, sceneID string, actor Actor, history []json.RawMessage, input string) (RunResult, error) {
	return r.RunObserved(ctx, sceneID, actor, history, input, nil)
}

func (r *Runtime) RunObserved(ctx context.Context, sceneID string, actor Actor, history []json.RawMessage, input string, observe func(Observation)) (RunResult, error) {
	if err := ctx.Err(); err != nil {
		return RunResult{}, err
	}
	s, ok := r.catalog.scenes[sceneID]
	if !ok {
		return RunResult{}, ErrSceneNotFound
	}
	if s.userRequiredBy != "" && actor.UserID <= 0 {
		return RunResult{}, fmt.Errorf("%w: %s", ErrAuthenticationRequired, s.userRequiredBy)
	}
	if !utf8.ValidString(input) || strings.TrimSpace(input) == "" {
		return RunResult{}, ErrInvalidRequest
	}
	if s.config.Input.Type == "object" {
		raw, err := s.config.Input.normalize(json.RawMessage(input), "input")
		if err != nil {
			return RunResult{}, &ContractError{ErrInvalidRequest, err}
		}
		input = string(raw)
	} else if err := withinLength("input", utf8.RuneCountInString(input), s.config.Input.MinLength, s.config.Input.MaxLength); err != nil {
		return RunResult{}, &ContractError{ErrInvalidRequest, err}
	}
	if s.config.SingleTurn {
		history = nil
	}
	baseLen := len(history)
	t := turn{messages: slices.Clone(history), loadedBefore: make(map[string]bool), loadedInTurn: make(map[string]bool), observe: observe}
	if err := t.start(ctx, s, r.catalog.reg, actor, input); err != nil {
		return RunResult{}, err
	}
	req := llm.Request{Model: s.config.Model, ExtraBody: s.config.ModelParams, Tools: s.tools}
	if s.config.Output.Type == "object" {
		req.ResponseFormat = &llm.ResponseFormat{Type: "json_object"}
	}
	toolCalls := 0
	for step := 1; step <= int(s.config.Limits.MaxLLMCalls); step++ {
		if err := ctx.Err(); err != nil {
			return RunResult{}, err
		}
		req.Messages = projectMessagesForModel(t.messages, r.catalog.skillTool.SupersededNote)
		result, err := r.client.Complete(ctx, req)
		if cancelErr := ctx.Err(); cancelErr != nil {
			return RunResult{}, cancelErr
		}
		if err != nil {
			switch {
			case errors.Is(err, llm.ErrTruncated):
				return RunResult{}, fmt.Errorf("%w: %w", ErrOutputTruncated, err)
			case errors.Is(err, llm.ErrInvalidResponse):
				return RunResult{}, fmt.Errorf("%w: %w", ErrInvalidOutput, err)
			default:
				return RunResult{}, err
			}
		}
		if len(result.Choices) == 0 {
			return RunResult{}, ErrInvalidOutput
		}
		choice := result.Choices[0]
		if choice.FinishReason == llm.FinishLength {
			return RunResult{}, ErrOutputTruncated
		}
		assistant, err := choice.Assistant()
		if err != nil {
			return RunResult{}, fmt.Errorf("%w: %w", ErrInvalidOutput, err)
		}
		switch choice.FinishReason {
		case llm.FinishStop:
			out, err := finalOutput(s.config.Output, assistant.Content)
			if err != nil {
				return RunResult{}, err
			}
			t.messages = append(t.messages, choice.Message)
			return RunResult{Output: out, NewMessages: slices.Clone(t.messages[baseLen:])}, nil
		case llm.FinishToolCalls:
			if step == int(s.config.Limits.MaxLLMCalls) {
				return RunResult{}, ErrMaxStepsExceeded
			}
			if toolCalls+len(assistant.ToolCalls) > int(s.config.Limits.MaxToolCalls) {
				return RunResult{}, ErrMaxToolCallsExceeded
			}
			toolCalls += len(assistant.ToolCalls)
			t.messages = append(t.messages, choice.Message)
			for _, call := range assistant.ToolCalls {
				if err := t.execute(ctx, s, r.catalog.skillTool, actor, call); err != nil {
					return RunResult{}, err
				}
			}
		default:
			return RunResult{}, ErrInvalidOutput
		}
	}
	return RunResult{}, ErrMaxStepsExceeded
}
