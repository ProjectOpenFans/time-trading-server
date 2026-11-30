package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"time-trading-server/internal/llm"
)

func TestStructuredRunChecksBothSides(t *testing.T) {
	schemas := map[string]any{
		"input":  json.RawMessage(`{"type":"object","properties":{"tags":{"type":"array","items":{"type":"string"}}},"required":["tags"],"additionalProperties":false}`),
		"output": json.RawMessage(`{"type":"object","properties":{"cents":{"type":"integer","minimum":0},"note":{"type":"string","minLength":1}},"required":["cents","note"],"additionalProperties":false}`),
	}
	model := &scriptedModel{replies: []llm.Result{
		reply(llm.FinishStop, `{"note":"missing"}`),
		reply(llm.FinishStop, `{"cents":-1,"note":"negative"}`),
		reply(llm.FinishStop, `{"cents":0,"note":""}`),
		reply(llm.FinishStop, `{"cents":0.0,"note":"空"}`),
	}}
	r := testRuntime(t, NewRegistry(nil, nil), model, "estimate", schemas)
	for _, input := range []string{`{}`, `{"tags":null}`, `{"tags":[1]}`, `{"tags":[],"x":true}`, `{"tags":[],"tags":[]}`} {
		res, err := r.Run(t.Context(), supportID, Actor{}, nil, input)
		if !errors.Is(err, ErrInvalidRequest) || len(res.NewMessages) != 0 || len(model.requests) != 0 {
			t.Fatalf("invalid input %s: %+v, %v", input, res, err)
		}
	}
	for _, path := range []string{"output.cents", "output.cents", "output.note"} {
		res, err := r.Run(t.Context(), supportID, Actor{}, nil, `{"tags":[]}`)
		if !errors.Is(err, ErrInvalidOutput) || !strings.Contains(err.Error(), path) || len(res.NewMessages) != 0 {
			t.Fatalf("invalid output %s: %+v, %v", path, res, err)
		}
	}
	var in struct {
		Tags []string `json:"tags"`
	}
	in.Tags = []string{}
	type estimate struct {
		Cents int64
		Note  string
	}
	def, err := r.catalog.Definition(supportID)
	if err != nil {
		t.Fatal(err)
	}
	signature, err := def.Signature()
	if err != nil {
		t.Fatal(err)
	}
	delete(def.Output.Properties, "note")
	client := r.ForActor(Actor{})
	if _, err := callAgent[estimate](t.Context(), client, supportID, "old", in); err == nil || len(model.requests) != 3 {
		t.Fatal("stale binding called the model", err)
	}
	out, err := callAgent[estimate](t.Context(), client, supportID, signature, in)
	if err != nil || out.Cents != 0 || out.Note != "空" {
		t.Fatal(out, err)
	}
	req := model.requests[3]
	if req.ResponseFormat.Type != "json_object" || contentOf(t, req.Messages[1]) != `{"tags":[]}` || !strings.Contains(contentOf(t, req.Messages[0]), `"minimum":0`) {
		t.Fatal(req)
	}
}

func TestContractNamesAndInvalidSchemas(t *testing.T) {
	if name, err := GoName("get-api-id"); err != nil || name != "GetAPIID" {
		t.Fatal(name, err)
	}
	for _, schema := range []string{
		`{"type":"object","properties":{"foo_2":{"type":"string"},"foo2":{"type":"string"}}}`,
		`{"type":"object","required":["missing"]}`,
		`{"type":"object","properties":{"items":{"type":"array"}}}`,
		`{"type":"object","properties":{"size":{"type":"integer","minimum":9,"maximum":8}}}`,
		`{"type":"string","minItems":2}`,
		`{"type":"string","unexpected":true}`,
		`{"type":"string","minLength":null}`,
		`{"type":"object","properties":{"amount":{"type":"integer","minimum":"0"}}}`,
		`{"type":"object","properties":{"tag":{"type":"string"},"tag":{"type":"integer"}}}`,
	} {
		files := catalogFiles(t)
		changeConfig(t, files, sceneFile, map[string]any{"input": json.RawMessage(schema)})
		if _, err := LoadCatalogFromFS(files, NewRegistry(nil, nil)); err == nil {
			t.Errorf("accepted %s", schema)
		}
	}
	files := catalogFiles(t)
	for _, id := range []string{"agent-v2", "agent-v-2"} {
		config := *files[sceneFile]
		path := "scenes/" + id + "/agent.json"
		files[path] = &config
		changeConfig(t, files, path, map[string]any{"id": id})
		files["scenes/"+id+"/system.md"] = files[promptFile]
	}
	if _, err := LoadCatalogFromFS(files, NewRegistry(nil, nil)); err == nil || !strings.Contains(err.Error(), "AgentV2") {
		t.Fatal(err)
	}
}

func TestTextClient(t *testing.T) {
	r := testRuntime(t, NewRegistry(nil, nil), modelFunc(func(context.Context, llm.Request) (llm.Result, error) {
		return reply(llm.FinishStop, "reply"), nil
	}), "plain", nil)
	def, err := r.catalog.Definition(supportID)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := def.Signature()
	if err != nil {
		t.Fatal(err)
	}
	out, err := callAgent[string](t.Context(), r.ForActor(Actor{}), supportID, sig, "hello")
	if err != nil || out != "reply" {
		t.Fatal(out, err)
	}
}

func TestIntegerPrecision(t *testing.T) {
	schema := Schema{Type: "integer"}
	for raw, want := range map[string]string{"9007199254740993": "9007199254740993", "1.2e1": "12", "2.5": "", "9223372036854775808": "", "1e-100000000": "", "0e-100000000": "0"} {
		result, err := schema.normalize(json.RawMessage(raw), "value")
		if want == "" && err == nil || want != "" && (err != nil || string(result) != want) {
			t.Fatalf("%s: %s, %v", raw, result, err)
		}
	}
}
