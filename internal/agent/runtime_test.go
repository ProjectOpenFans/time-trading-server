package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/llm"
)

type modelFunc func(context.Context, llm.Request) (llm.Result, error)

func (f modelFunc) Complete(ctx context.Context, req llm.Request) (llm.Result, error) {
	return f(ctx, req)
}

func testRuntime(t *testing.T, reg *Registry, model Completer, prompt string, changes map[string]any) *Runtime {
	t.Helper()
	files := catalogFiles(t)
	files[promptFile].Data = []byte(prompt)
	changeConfig(t, files, sceneFile, changes)
	catalog, err := LoadCatalogFromFS(files, reg)
	if err != nil {
		t.Fatal(err)
	}
	return NewRuntime(catalog, model)
}

func toolCall(id, name, args string) llm.ToolCall {
	call := llm.ToolCall{ID: id, Type: "function"}
	call.Function.Name, call.Function.Arguments = name, args
	return call
}

func reply(reason string, content any, calls ...llm.ToolCall) llm.Result {
	message := map[string]any{"role": "assistant", "content": content, "reasoning_content": "private reasoning", "vendor_field": true}
	if len(calls) > 0 {
		message["tool_calls"] = calls
	}
	raw, err := json.Marshal(message)
	if err != nil {
		panic(err)
	}
	return llm.Result{Choices: []llm.Choice{{Message: raw, FinishReason: reason}}}
}

func contentOf(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var message struct{ Content string }
	if err := json.Unmarshal(raw, &message); err != nil {
		t.Fatal(err)
	}
	return message.Content
}

type observedEvents []TraceEvent

func (events *observedEvents) record(o Observation) {
	*events = append(*events, o.Event)
}

type scriptedModel struct {
	replies  []llm.Result
	requests []llm.Request
}

func (m *scriptedModel) Complete(_ context.Context, req llm.Request) (llm.Result, error) {
	i := len(m.requests)
	m.requests = append(m.requests, req)
	if i >= len(m.replies) {
		return llm.Result{}, fmt.Errorf("unexpected model call %d", i+1)
	}
	return m.replies[i], nil
}

func TestToolArgumentsAndPermissions(t *testing.T) {
	for _, tc := range []struct {
		name, args string
		want       error
	}{
		{"get_current_time", "", ErrInvalidToolArgs}, {"get_current_time", `""`, ErrInvalidToolArgs}, {"get_current_time", "null", ErrInvalidToolArgs},
		{"get_current_time", "[]", ErrInvalidToolArgs}, {"get_current_time", "{", ErrInvalidToolArgs}, {"get_current_time", "{}{}", ErrInvalidToolArgs},
		{"get_current_time", `{"extra":true}`, ErrInvalidToolArgs}, {readSkill, `{}`, ErrInvalidToolArgs}, {readSkill, `{"id":null}`, ErrInvalidToolArgs},
		{readSkill, `{"id":123}`, ErrInvalidToolArgs}, {readSkill, `{"ID":"platform-policy-guide"}`, ErrInvalidToolArgs},
		{readSkill, `{"id":"platform-policy-guide","x":0}`, ErrInvalidToolArgs}, {readSkill, `{"id":"x","id":"platform-policy-guide"}`, ErrInvalidToolArgs},
		{readSkill, `{"id":"elsewhere"}`, ErrForbiddenSkill}, {"get_self_profile", "{}", ErrForbiddenToolCall},
	} {
		t.Run(tc.name+"/"+tc.args, func(t *testing.T) {
			model := &scriptedModel{replies: []llm.Result{reply(llm.FinishToolCalls, nil, toolCall("a", tc.name, tc.args))}}
			r := testRuntime(t, NewRegistry(nil, nil), model, "plain", nil)
			result, err := r.Run(t.Context(), supportID, Actor{1}, nil, "hello")
			if !errors.Is(err, tc.want) || len(result.NewMessages) > 0 || len(model.requests) != 1 {
				t.Fatalf("%+v %v", result, err)
			}
		})
	}
	if _, err := skillArgument("{\"id\":\"\xff\"}"); !errors.Is(err, ErrInvalidToolArgs) {
		t.Fatal(err)
	}
	model := &scriptedModel{replies: []llm.Result{reply(llm.FinishToolCalls, nil, toolCall("a", readSkill, "{}"))}}
	r := testRuntime(t, NewRegistry(nil, nil), model, "plain", map[string]any{"skills": []string{}})
	if _, err := r.Run(t.Context(), supportID, Actor{1}, nil, "hi"); !errors.Is(err, ErrForbiddenToolCall) {
		t.Fatal(err)
	}
}

func TestRuntimeCallsAndPlainFollowups(t *testing.T) {
	now := time.Date(2026, 7, 1, 9, 10, 11, 0, time.FixedZone("server", -3*3600-30*60))
	clock := toolCall("a", "get_current_time", " \t{ \r\n } ")
	batch := reply(llm.FinishToolCalls, nil, clock, toolCall("b", "get_current_time", "{}"))
	stop := reply(llm.FinishStop, " done ")
	model := &scriptedModel{replies: []llm.Result{batch, stop, stop}}
	r := testRuntime(t, NewRegistry(nil, func() time.Time { return now }), model, "plain", map[string]any{"model": "custom", "model_params": map[string]any{"temperature": 0}})
	var events observedEvents
	res, err := r.RunObserved(t.Context(), supportID, Actor{1}, nil, "first", events.record)
	if err != nil {
		t.Fatal(err)
	}
	req := model.requests[1]
	if req.Model != "custom" || string(req.ExtraBody["temperature"]) != "0" || req.ResponseFormat != nil || len(req.Tools) != 2 || contentOf(t, req.Messages[1]) != "first" {
		t.Fatal(req)
	}
	if !bytes.Equal(req.Messages[2], batch.Choices[0].Message) || !bytes.Equal(res.NewMessages[5], stop.Choices[0].Message) || res.Output.Text != " done " {
		t.Fatal(res)
	}
	if len(events) != 2 {
		t.Fatalf("tool events: %+v", events)
	}
	for i, id := range []string{"a", "b"} {
		expected := llm.NewToolMessage(id, `{"current_time":"2026-07-01T09:10:11-03:30"}`)
		if !bytes.Equal(req.Messages[i+3], expected) || events[i] != (TraceEvent{"tool_call", "get_current_time", "ok", id}) {
			t.Fatalf("call %s: message %s, event %+v", id, req.Messages[i+3], events[i])
		}
	}
	var nextEvents observedEvents
	next, err := r.RunObserved(t.Context(), supportID, Actor{1}, res.NewMessages, "second", nextEvents.record)
	if err != nil || len(next.NewMessages) != 2 || len(nextEvents) != 0 || contentOf(t, next.NewMessages[0]) != "second" {
		t.Fatalf("followup: %+v, events %+v, err %v", next, nextEvents, err)
	}
}

func TestToolObservationsSurviveFailedTurn(t *testing.T) {
	model := &scriptedModel{replies: []llm.Result{
		reply(llm.FinishToolCalls, nil, toolCall("a", "get_current_time", "{}"), toolCall("b", "get_current_time", `{"extra":true}`)),
	}}
	r := testRuntime(t, NewRegistry(nil, time.Now), model, "plain", nil)
	var observations []Observation
	result, err := r.RunObserved(t.Context(), supportID, Actor{}, nil, "time?", func(o Observation) {
		observations = append(observations, o)
	})
	if !errors.Is(err, ErrInvalidToolArgs) || !reflect.DeepEqual(result, RunResult{}) || len(observations) != 2 {
		t.Fatalf("result %+v, err %v, observations %+v", result, err, observations)
	}
	first, failed := observations[0], observations[1]
	if first.Event.ToolCallID != "a" || first.Err != nil || len(first.Result) == 0 {
		t.Fatalf("completed tool: %+v", first)
	}
	if failed.Event.ToolCallID != "b" || !errors.Is(failed.Err, ErrInvalidToolArgs) {
		t.Fatalf("failed tool: %+v", failed)
	}
}

func TestSingleTurnUsesCurrentInputAndToolResults(t *testing.T) {
	model := &scriptedModel{replies: []llm.Result{
		reply(llm.FinishToolCalls, nil, toolCall("clock", "get_current_time", "{}")),
		reply(llm.FinishStop, "done"),
	}}
	r := testRuntime(t, NewRegistry(nil, time.Now), model, "current system", map[string]any{"single_turn": true})
	previous := []json.RawMessage{llm.NewSystemMessage("old system"), llm.NewUserMessage("old tags")}
	result, err := r.Run(t.Context(), supportID, Actor{}, previous, "current tags")
	if err != nil {
		t.Fatal(err)
	}
	first := model.requests[0].Messages
	if len(first) != 2 || !strings.Contains(contentOf(t, first[0]), "current system") || contentOf(t, first[1]) != "current tags" {
		t.Fatalf("first model request: %s", first)
	}
	next := model.requests[1].Messages
	if len(next) != 4 || !strings.Contains(contentOf(t, next[3]), "current_time") || len(result.NewMessages) != 5 {
		t.Fatalf("tool exchange: %s, completed turn: %s", next, result.NewMessages)
	}
}

func TestRuntimeFinalOutputs(t *testing.T) {
	for _, tc := range []struct {
		name, format   string
		response       llm.Result
		upstream, want error
	}{
		{"blank", "text", reply(llm.FinishStop, " \n"), nil, ErrInvalidOutput}, {"null", "text", reply(llm.FinishStop, nil), nil, ErrInvalidOutput},
		{"stop with tool", "text", reply(llm.FinishStop, "x", toolCall("a", "get_current_time", "{}")), nil, ErrInvalidOutput},
		{"no choices", "text", llm.Result{}, nil, ErrInvalidOutput}, {"filtered", "text", reply(llm.FinishContentFilter, nil), nil, ErrInvalidOutput},
		{"unknown", "text", reply("other", "ok"), nil, ErrInvalidOutput}, {"text length", "text", reply(llm.FinishLength, "half"), nil, ErrOutputTruncated},
		{"json length", "json_object", reply(llm.FinishLength, "{}"), nil, ErrOutputTruncated}, {"json object", "json_object", reply(llm.FinishStop, " \t{\"x\":2}\r\n"), nil, nil},
		{"json array", "json_object", reply(llm.FinishStop, "[]"), nil, ErrInvalidOutput}, {"json trailing", "json_object", reply(llm.FinishStop, "{}{}"), nil, ErrInvalidOutput},
		{"json broken", "json_object", reply(llm.FinishStop, "{"), nil, ErrInvalidOutput}, {"client truncation", "json_object", llm.Result{}, errors.Join(llm.ErrInvalidResponse, llm.ErrTruncated), ErrOutputTruncated},
		{"client invalid", "json_object", llm.Result{}, llm.ErrInvalidResponse, ErrInvalidOutput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := modelFunc(func(_ context.Context, req llm.Request) (llm.Result, error) {
				if tc.format == "json_object" && (req.ResponseFormat == nil || req.ResponseFormat.Type != "json_object") {
					t.Fatal(req.ResponseFormat)
				}
				return tc.response, tc.upstream
			})
			schemaType := "string"
			if tc.format == "json_object" {
				schemaType = "object"
			}
			r := testRuntime(t, NewRegistry(nil, nil), model, "plain", map[string]any{"output": map[string]string{"type": schemaType}})
			res, err := r.Run(t.Context(), supportID, Actor{1}, nil, "hi")
			if !errors.Is(err, tc.want) {
				t.Fatalf("%v want %v", err, tc.want)
			}
			if tc.want == nil && (string(res.Output.JSON) != `{"x":2}` || res.Output.Text != "" || res.Output.Type != "json_object") {
				t.Fatal(res)
			}
			if tc.want != nil && len(res.NewMessages) > 0 {
				t.Fatal(res)
			}
		})
	}
}

func TestRuntimeLimits(t *testing.T) {
	for _, tc := range []struct {
		name               string
		batches            []int
		wantLLM, wantTools int
		want               error
	}{
		{"tenth call stops", []int{1, 1, 1, 1, 1, 1, 1, 1, 1, 0}, 10, 9, nil},
		{"last call cannot execute tools", []int{1, 1, 1, 1, 1, 1, 1, 1, 1, 1}, 10, 9, ErrMaxStepsExceeded},
		{"ten tools", []int{10, 0}, 2, 10, nil},
		{"oversize first batch", []int{11}, 1, 0, ErrMaxToolCallsExceeded},
		{"oversize later batch", []int{9, 2}, 2, 9, ErrMaxToolCallsExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls, tools int
			reg := NewRegistry(nil, func() time.Time { tools++; return time.Unix(0, 0) })
			r := testRuntime(t, reg, modelFunc(func(context.Context, llm.Request) (llm.Result, error) {
				n := tc.batches[calls]
				calls++
				if n == 0 {
					return reply(llm.FinishStop, "ok"), nil
				}
				batch := make([]llm.ToolCall, n)
				for i := range batch {
					batch[i] = toolCall(fmt.Sprint(i), "get_current_time", "{}")
				}
				return reply(llm.FinishToolCalls, nil, batch...), nil
			}), "plain", nil)
			res, err := r.Run(t.Context(), supportID, Actor{1}, nil, "go")
			if !errors.Is(err, tc.want) || calls != tc.wantLLM || tools != tc.wantTools || tc.want != nil && len(res.NewMessages) > 0 {
				t.Fatalf("calls %d tools %d result %+v err %v", calls, tools, res, err)
			}
		})
	}
	model := &scriptedModel{replies: []llm.Result{reply(llm.FinishToolCalls, nil, toolCall("a", readSkill, `{"id":"platform-policy-guide"}`), toolCall("b", readSkill, `{"id":"platform-policy-guide"}`))}}
	r := testRuntime(t, NewRegistry(nil, nil), model, "plain", map[string]any{"limits": map[string]int{"max_tool_calls": 1}})
	if _, err := r.Run(t.Context(), supportID, Actor{1}, nil, "go"); !errors.Is(err, ErrMaxToolCallsExceeded) {
		t.Fatal(err)
	}
}

func TestRuntimeFailureIsolationAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	reg := NewRegistry(nil, func() time.Time { calls++; cancel(); return time.Unix(0, 0) })
	model := modelFunc(func(_ context.Context, req llm.Request) (llm.Result, error) {
		req.Messages[0][0] = '!'
		return reply(llm.FinishToolCalls, nil, toolCall("a", "get_current_time", "{}"), toolCall("b", "get_current_time", "{}")), nil
	})
	r := testRuntime(t, reg, model, "plain", nil)
	backing := []json.RawMessage{llm.NewSystemMessage("unchanged"), llm.NewUserMessage("sentinel"), llm.NewUserMessage("sentinel")}
	history := backing[:1]
	before, _ := json.Marshal(backing)
	res, err := r.Run(ctx, supportID, Actor{1}, history, "go")
	after, _ := json.Marshal(backing)
	if !errors.Is(err, context.Canceled) || calls != 1 || !reflect.DeepEqual(res, RunResult{}) || !slices.Equal(before, after) {
		t.Fatalf("cancel %v calls %d backing %s", err, calls, after)
	}
	if _, err := r.Run(ctx, "bad", Actor{}, nil, ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id    string
		input string
		err   error
	}{{"missing", "hi", ErrSceneNotFound}, {supportID, strings.Repeat(" ", 3), ErrInvalidRequest}, {supportID, "\xff", ErrInvalidRequest}} {
		if _, err := r.Run(t.Context(), tc.id, Actor{1}, nil, tc.input); !errors.Is(err, tc.err) {
			t.Fatal(err)
		}
	}
}

func TestAnonymousRunWithPublicTool(t *testing.T) {
	model := &scriptedModel{replies: []llm.Result{
		reply(llm.FinishToolCalls, nil, toolCall("clock", "get_current_time", "{}")),
		reply(llm.FinishStop, "done"),
	}}
	r := testRuntime(t, NewRegistry(nil, time.Now), model, "plain", nil)
	var events observedEvents
	result, err := r.RunObserved(t.Context(), supportID, Actor{}, nil, "time?", events.record)
	if err != nil || result.Output.Text != "done" || len(events) != 1 || events[0].Name != "get_current_time" {
		t.Fatalf("anonymous run: %+v, events %+v, err %v", result, events, err)
	}
}

func TestSelfProfileRequiresUserOnEveryTurn(t *testing.T) {
	model := &scriptedModel{}
	r := testRuntime(t, NewRegistry(nil, nil), model, "plain", map[string]any{"tools": []string{selfProfile}})
	for _, history := range [][]json.RawMessage{nil, {llm.NewSystemMessage("previous turn")}} {
		result, err := r.Run(t.Context(), supportID, Actor{}, history, "hi")
		if !errors.Is(err, ErrAuthenticationRequired) || len(result.NewMessages) != 0 || len(model.requests) != 0 {
			t.Fatalf("anonymous self profile: %+v, %v, model calls %d", result, err, len(model.requests))
		}
	}
}

func TestPrivateToolRequiresUserAndReceivesActor(t *testing.T) {
	const name = "list_my_bookings"
	var calledAs int64
	reg := NewRegistry(nil, nil)
	tool := Tool{
		Parameters: json.RawMessage(`{"type":"object"}`), RequiresUser: true,
		Run: func(_ context.Context, actor Actor, _ string) (json.RawMessage, error) {
			calledAs = actor.UserID
			return json.RawMessage(`[]`), nil
		},
	}
	if err := reg.BindTool(name, tool); err != nil {
		t.Fatal(err)
	}
	tool.RequiresUser = false
	if err := reg.BindTool(name, tool); err != nil {
		t.Fatal(err)
	}
	files := catalogFiles(t)
	files[promptFile].Data = []byte("plain")
	changeConfig(t, files, "runtime.json", map[string]any{"tools": map[string]any{
		"get_current_time":    map[string]string{"description": "clock"},
		selfProfile:           map[string]string{"description": "own profile"},
		publishedBuyRequest:   map[string]string{"description": "buyer materials"},
		"get_target_seller":   map[string]string{"description": "selected seller"},
		"preview_buy_pricing": map[string]string{"description": "price preview"},
		"get_my_availability": map[string]string{"description": "own calendar"},
		PublishBuyRequest:     map[string]string{"description": "submit this draft"},
		SaveSellerProfile:     map[string]string{"description": "save this preview"},
		name:                  map[string]string{"description": "my bookings"},
	}})
	changeConfig(t, files, sceneFile, map[string]any{"tools": []string{name}})
	catalog, err := LoadCatalogFromFS(files, reg)
	if err != nil {
		t.Fatal(err)
	}
	model := &scriptedModel{replies: []llm.Result{
		reply(llm.FinishToolCalls, nil, toolCall("bookings", name, "{}")),
		reply(llm.FinishStop, "done"),
	}}
	r := NewRuntime(catalog, model)
	if _, err := r.Run(t.Context(), supportID, Actor{}, nil, "check"); !errors.Is(err, ErrAuthenticationRequired) || len(model.requests) != 0 {
		t.Fatalf("anonymous private tool: err %v, model calls %d", err, len(model.requests))
	}
	if _, err := r.Run(t.Context(), supportID, Actor{UserID: 42}, nil, "check"); err != nil || calledAs != 42 {
		t.Fatalf("private tool: err %v, user %d", err, calledAs)
	}
}
