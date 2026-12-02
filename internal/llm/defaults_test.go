package llm

import (
	"encoding/json"
	"testing"
)

func TestClientTencentDefaults(t *testing.T) {
	for _, tt := range []struct {
		name    string
		baseURL string
	}{
		{name: "default URL"},
		{name: "explicit Tencent URL", baseURL: "https://freeinference.qq.com/v1/"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client, err := NewClient(tt.baseURL, "", "")
			if err != nil {
				t.Fatal(err)
			}
			if client.endpoint != "https://freeinference.qq.com/v1/chat/completions" {
				t.Errorf("unexpected endpoint %q", client.endpoint)
			}
			raw, err := client.RequestBody(Request{Messages: []json.RawMessage{NewUserMessage("hello")}})
			if err != nil {
				t.Fatal(err)
			}
			var req Request
			if err := json.Unmarshal(raw, &req); err != nil {
				t.Fatal(err)
			}
			if req.Model != "deepseek-v4.1-flash" {
				t.Errorf("unexpected default model %q", req.Model)
			}
		})
	}
}
