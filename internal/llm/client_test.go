package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func requireJSON(t *testing.T, got json.RawMessage, want string) {
	t.Helper()
	decode := func(raw []byte) any {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var value any
		if err := dec.Decode(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	if !reflect.DeepEqual(decode(got), decode([]byte(want))) {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestCompleteSendsOnlySuppliedMessages(t *testing.T) {
	requests := make(chan map[string]json.RawMessage, 3)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/provider/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer test-key" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("unexpected upstream path, method or headers")
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		requests <- body
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"total_tokens":12,"provider_details":{"cached":3}}}`)
	}))
	defer provider.Close()
	client, err := NewClient(provider.URL+"/provider/v1/", "test-key", "")
	if err != nil {
		t.Fatal(err)
	}
	image := json.RawMessage(`{"role":"user","content":[{"type":"text","text":"describe"},{"type":"image_url","image_url":{"url":"https://example.test/pic.png"}},{"type":"image_url","image_url":{"url":"data:image/png;base64,AQID"}}]}`)
	result, err := client.Complete(t.Context(), Request{
		Model: "chosen-model", Messages: []json.RawMessage{image},
		ExtraBody: map[string]json.RawMessage{"thinking": json.RawMessage(`{"type":"disabled"}`), "temperature": json.RawMessage("0")},
	})
	if err != nil {
		t.Fatal(err)
	}
	first := <-requests
	requireJSON(t, first["messages"], "["+string(image)+"]")
	requireJSON(t, first["model"], `"chosen-model"`)
	requireJSON(t, first["thinking"], `{"type":"disabled"}`)
	if string(first["temperature"]) != "0" || string(first["stream"]) != "false" || len(first) != 5 {
		t.Fatalf("request fields: %v", first)
	}
	requireJSON(t, result.Usage, `{"provider_details":{"cached":3},"total_tokens":12}`)
	user := json.RawMessage(`{"role":"user","content":"hello"}`)
	if _, err := client.Complete(t.Context(), Request{Messages: []json.RawMessage{user}}); err != nil {
		t.Fatal(err)
	}
	second := <-requests
	requireJSON(t, second["model"], `"deepseek-flash"`)
	requireJSON(t, second["messages"], "["+string(user)+"]")
	if len(second) != 3 || len(requests) != 0 {
		t.Fatalf("unexpected fields or extra requests: %v", second)
	}
}

func TestCompleteRoundTripsFunctionCalls(t *testing.T) {
	const assistant = `{"role":"assistant","content":null,"reasoning_content":"keep","vendor":{"counter":9007199254740993},"tool_calls":[{"id":"first","type":"function","function":{"name":"lookup","arguments":"{ \"room\": 1 }"}},{"id":"second","type":"function","function":{"name":"lookup","arguments":"{\"room\":2}"},"extra":true}]}`
	var calls atomic.Int32
	secondRequest := make(chan Request, 1)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if len(request.Tools) != 1 || request.Tools[0].Function.Name != "lookup" || string(request.ToolChoice) != `"auto"` || request.ResponseFormat == nil || request.ResponseFormat.Type != "json_object" {
			t.Errorf("tool settings: %+v", request)
		}
		switch calls.Add(1) {
		case 1:
			fmt.Fprintf(w, `{"choices":[{"message":%s,"finish_reason":"tool_calls"}]}`, assistant)
		case 2:
			secondRequest <- request
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"{\"average\":23}"},"finish_reason":"stop"}]}`)
		default:
			t.Error("unexpected extra model call")
		}
	}))
	defer provider.Close()
	client, err := NewClient(provider.URL, "fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	req := Request{
		Messages:   []json.RawMessage{json.RawMessage(`{"role":"user","content":"lookup"}`)},
		Tools:      []Tool{{Type: "function", Function: Function{Name: "lookup", Parameters: json.RawMessage(`{"type":"object"}`)}}},
		ToolChoice: json.RawMessage(`"auto"`), ResponseFormat: &ResponseFormat{Type: "json_object"},
	}
	first, err := client.Complete(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	message, err := first.Choices[0].Assistant()
	if err != nil || message.Content != nil || len(message.ToolCalls) != 2 || message.ToolCalls[0].Function.Arguments != `{ "room": 1 }` || calls.Load() != 1 {
		t.Fatalf("tool turn: %+v, %v", message, err)
	}
	req.Messages = append(req.Messages, first.Choices[0].Message,
		json.RawMessage(`{"role":"tool","tool_call_id":"first","content":"22"}`),
		json.RawMessage(`{"role":"tool","tool_call_id":"second","content":"24"}`))
	last, err := client.Complete(t.Context(), req)
	if err != nil || calls.Load() != 2 || last.Choices[0].FinishReason != "stop" {
		t.Fatalf("final response: %+v, %v", last, err)
	}
	sent := <-secondRequest
	if len(sent.Messages) != 4 {
		t.Fatalf("history length: %d", len(sent.Messages))
	}
	requireJSON(t, sent.Messages[1], assistant)
	requireJSON(t, sent.Messages[2], `{"role":"tool","tool_call_id":"first","content":"22"}`)
	requireJSON(t, sent.Messages[3], `{"role":"tool","tool_call_id":"second","content":"24"}`)
}

func TestInvalidOptionsNeverReachProvider(t *testing.T) {
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer provider.Close()
	client, err := NewClient(provider.URL, "fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range []Request{
		{Stream: true},
		{ExtraBody: map[string]json.RawMessage{"model": json.RawMessage(`"other"`)}},
		{ExtraBody: map[string]json.RawMessage{"stream": json.RawMessage("true")}},
		{ExtraBody: map[string]json.RawMessage{"tools": json.RawMessage(`[]`)}},
	} {
		req.Messages = []json.RawMessage{json.RawMessage(`{"role":"user","content":"hello"}`)}
		if _, err := client.Complete(t.Context(), req); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("error = %v for %+v", err, req)
		}
	}
	unlinked := Request{Messages: []json.RawMessage{json.RawMessage(`{"role":"tool","content":"22"}`)}}
	if _, err := client.Complete(t.Context(), unlinked); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("unlinked tool result: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("%d unexpected upstream requests", calls.Load())
	}
}

func TestCompleteValidatesFinalJSONObject(t *testing.T) {
	for _, tc := range []struct {
		name, content, reason string
		valid                 bool
	}{
		{"object", " \n{\"ok\":true} ", "stop", true},
		{"blank", " \n ", "stop", false},
		{"broken", `{"ok":`, "stop", false},
		{"array", `[1]`, "stop", false},
		{"trailing object", `{}{}`, "stop", false},
		{"length even with valid JSON", `{}`, "length", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				content, _ := json.Marshal(tc.content)
				fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%s},"finish_reason":%q}]}`, content, tc.reason)
			}))
			defer provider.Close()
			client, err := NewClient(provider.URL, "fixture", "")
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Complete(t.Context(), Request{Messages: []json.RawMessage{json.RawMessage(`{"role":"user","content":"JSON"}`)}, ResponseFormat: &ResponseFormat{Type: "json_object"}})
			if tc.valid && err != nil || !tc.valid && !errors.Is(err, ErrInvalidResponse) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestCompleteDetectsFailedOrRedirectedResponses(t *testing.T) {
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Location", "/unexpected")
			w.WriteHeader(http.StatusTemporaryRedirect)
			return
		}
		fmt.Fprint(w, `{"error":{"message":"private provider detail"},"usage":{"total_tokens":3}}`)
	}))
	defer provider.Close()
	client, err := NewClient(provider.URL, "fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Messages: []json.RawMessage{json.RawMessage(`{"role":"user","content":"hello"}`)}}
	if _, err := client.Complete(t.Context(), req); err == nil || !strings.Contains(err.Error(), "307") || calls.Load() != 1 {
		t.Fatalf("redirect caused %d requests, error %v", calls.Load(), err)
	}
	if _, err := client.Complete(t.Context(), req); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("HTTP 200 error envelope: %v", err)
	}
}
