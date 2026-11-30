package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProjectBindingsMatchAgentDefinitions(t *testing.T) {
	dir := filepath.Join("..", "..")
	want, err := generate(os.DirFS(dir))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "bindings_gen.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("Agent 定义已更改，请在仓库根目录运行 go generate ./internal/agent 并提交生成文件")
	}
}

func TestRegenerateAfterAddingAndDeletingAgent(t *testing.T) {
	dir := t.TempDir()
	for _, file := range []string{"runtime.json", "infra.md"} {
		data, err := os.ReadFile(filepath.Join("..", "..", file))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	scene := filepath.Join(dir, "scenes", "get-api-id")
	if err := os.MkdirAll(scene, 0755); err != nil {
		t.Fatal(err)
	}
	config := `{
		"id":"get-api-id","system_prompt":"system.md",
		"input":{"type":"object","additionalProperties":false,"required":["tags"],
			"properties":{"user_id":{"type":"integer"},"tags":{"type":"array","items":{"type":"string"}}}},
		"output":{"type":"object","additionalProperties":true}
	}`
	for path, value := range map[string]string{"system.md": "prompt", "agent.json": config} {
		if err := os.WriteFile(filepath.Join(scene, path), []byte(value), 0644); err != nil {
			t.Fatal(err)
		}
	}

	out := filepath.Join(dir, "generated.go")
	if err := run(dir, out); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	source := strings.Join(strings.Fields(string(data)), " ")
	for _, want := range []string{"func (c *Client) GetAPIID(", "Tags []string `json:\"tags\"`", "UserID *int64 `json:\"user_id,omitempty\"`", "type GetAPIIDOutput map[string]json.RawMessage"} {
		if !strings.Contains(source, want) {
			t.Fatalf("missing %q in %s", want, data)
		}
	}
	stamp := time.Unix(1700000000, 0)
	if err := os.Chtimes(out, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := run(dir, out); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(stamp) {
		t.Fatal("unchanged bindings were rewritten")
	}
	if err := os.RemoveAll(scene); err != nil {
		t.Fatal(err)
	}
	if err := run(dir, out); err != nil {
		t.Fatal(err)
	}
	empty, err := os.ReadFile(out)
	if err != nil || bytes.Contains(empty, []byte("GetAPIID")) || bytes.Contains(empty, []byte("import")) {
		t.Fatalf("empty catalog: %s, %v", empty, err)
	}
}
