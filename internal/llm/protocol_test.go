package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProtocolResponseBoundaries(t *testing.T) {
	const reply = `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}]}`
	exact := append([]byte(reply), bytes.Repeat([]byte(" "), maxResponseBytes-len(reply))...)
	for _, tc := range []struct {
		name   string
		status int
		body   []byte
		want   error
	}{
		{"exactly 16 MiB", 200, exact, nil},
		{"one byte over", 200, append(bytes.Clone(exact), ' '), ErrInvalidResponse},
		{"invalid UTF-8 in string", 200, bytes.Replace([]byte(reply), []byte("ok"), []byte{0xff}, 1), ErrInvalidResponse},
		{"invalid JSON", 200, []byte("{"), ErrInvalidResponse},
		{"provider error", 200, []byte(`{"error":{"message":"private"}}`), ErrInvalidResponse},
		{"upstream summary", 429, bytes.Repeat([]byte("x"), 600), ErrUpstream},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				w.Write(tc.body)
			}))
			defer server.Close()
			client, err := NewClient(server.URL, "test", "")
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Complete(t.Context(), Request{Messages: []json.RawMessage{NewUserMessage("test")}})
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if tc.want == ErrUpstream {
				var upstream *UpstreamError
				if !errors.As(err, &upstream) || upstream.StatusCode != 429 || upstream.Detail != strings.Repeat("x", 512) || !strings.HasPrefix(err.Error(), "LLM returned HTTP 429") {
					t.Fatalf("upstream error: %v", err)
				}
			}
		})
	}
}

func TestProtocolRequestValidation(t *testing.T) {
	for _, key := range []string{"model", "messages", "stream", "tools", "tool_choice", "response_format", "extra_body"} {
		if err := ValidateExtraBody(map[string]json.RawMessage{key: json.RawMessage("null")}); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("reserved %s: %v", key, err)
		}
	}
	for _, raw := range []string{"", "  ", "x", "{}{}", "\"\xff\""} {
		if err := ValidateExtraBody(map[string]json.RawMessage{"custom": json.RawMessage(raw)}); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("extra %q: %v", raw, err)
		}
	}
	tool := Tool{Type: "function", Function: Function{Name: "get"}}
	requests := []Request{
		{Tools: []Tool{tool, tool}}, {ResponseFormat: &ResponseFormat{Type: "xml"}},
		{ToolChoice: json.RawMessage(`"auto"`)}, {ToolChoice: json.RawMessage(`{"type":"function"}`)},
		{ToolChoice: json.RawMessage("null")}, {ExtraBody: map[string]json.RawMessage{"custom": nil}},
	}
	for _, raw := range []string{"  ", "[]", "null", "{", "{}{}", "1"} {
		tool.Function.Parameters = json.RawMessage(raw)
		requests = append(requests, Request{Tools: []Tool{tool}})
	}
	for _, req := range requests {
		req.Messages = []json.RawMessage{NewUserMessage("check")}
		if _, err := req.body("model"); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%+v: %v", req, err)
		}
	}
	for _, format := range []string{"text", "json_object"} {
		req := Request{Messages: []json.RawMessage{NewSystemMessage("rules"), NewUserMessage("hi"), NewToolMessage("a", "{}")}, ToolChoice: json.RawMessage(` "none" `), ResponseFormat: &ResponseFormat{Type: format}, ExtraBody: map[string]json.RawMessage{"custom": json.RawMessage("null")}}
		if _, err := req.body(""); err != nil {
			t.Fatal(err)
		}
	}
}

func TestProtocolFinishAndCallIDs(t *testing.T) {
	const call = `{"id":"x","type":"function","function":{"name":"get","arguments":"{}"}}`
	for _, tc := range []struct{ reason, calls string }{{FinishStop, call}, {FinishLength, call}, {FinishToolCalls, call + "," + call}} {
		result := Result{Choices: []Choice{{FinishReason: tc.reason, Message: json.RawMessage(`{"role":"assistant","tool_calls":[` + tc.calls + `]}`)}}}
		if err := result.validate(nil); !errors.Is(err, ErrInvalidResponse) {
			t.Errorf("%s: %v", tc.reason, err)
		}
	}
	result := Result{Choices: []Choice{{FinishReason: FinishLength, Message: json.RawMessage(`{"role":"assistant","content":"{}"}`)}}}
	err := result.validate(&ResponseFormat{Type: "json_object"})
	if !errors.Is(err, ErrTruncated) || !errors.Is(err, ErrInvalidResponse) {
		t.Fatal(err)
	}
}

type protocolTransport func(*http.Request) (*http.Response, error)

func (f protocolTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type brokenReader struct{ err error }

func (r brokenReader) Read([]byte) (int, error) { return 0, r.err }

func TestProtocolPreservesTransportErrors(t *testing.T) {
	for _, status := range []int{0, 200, 500} {
		client, err := NewClient("https://example.test", "test", "")
		if err != nil {
			t.Fatal(err)
		}
		client.http.Transport = protocolTransport(func(*http.Request) (*http.Response, error) {
			if status == 0 {
				return nil, context.DeadlineExceeded
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(brokenReader{context.DeadlineExceeded})}, nil
		})
		_, err = client.Complete(t.Context(), Request{Messages: []json.RawMessage{NewUserMessage("test")}})
		if !errors.Is(err, ErrUpstream) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("status %d: %v", status, err)
		}
	}
}
