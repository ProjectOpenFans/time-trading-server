package statechange

import (
	"encoding/json"
	"testing"
)

func TestDiffPreservesJSONFieldsAndTypes(t *testing.T) {
	before := json.RawMessage(`{"gone":false,"explicit":0,"big":9007199254740992,"nested":{"same":[1,2],"v":true}}`)
	after := json.RawMessage(`{"added":null,"explicit":null,"big":9007199254740993,"nested":{"v":false,"same":[1,2]}}`)
	changes, err := Diff(before, after)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(changes)
	want := `{"added":{"to":null},"big":{"from":9007199254740992,"to":9007199254740993},"explicit":{"from":0,"to":null},"gone":{"from":false},"nested":{"v":{"from":true,"to":false}}}`
	if err != nil || string(raw) != want {
		t.Fatalf("diff = %s, error = %v", raw, err)
	}
	changes, err = Diff(before, before)
	if err != nil || len(changes) != 0 {
		t.Fatalf("unchanged = %#v, error = %v", changes, err)
	}
}
