package llm

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestBlankModelIsRejectedBeforeSending(t *testing.T) {
	req := Request{Model: " \t\u3000", Messages: []json.RawMessage{NewUserMessage("test")}}
	if _, err := req.body("default-model"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("blank request model: %v", err)
	}
	if _, err := NewClient("", "", req.Model); err == nil {
		t.Error("accepted blank configured model")
	}
	req.Model = ""
	body, err := req.body("default-model")
	if err != nil {
		t.Fatal(err)
	}
	var sent struct{ Model string }
	if err := json.Unmarshal(body, &sent); err != nil || sent.Model != "default-model" {
		t.Fatalf("inherited model = %q, err %v", sent.Model, err)
	}
}
