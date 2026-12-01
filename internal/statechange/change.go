package statechange

import (
	"bytes"
	"encoding/json"
	"reflect"
)

const (
	User  = "user"
	Agent = "agent"
)

type Changes map[string]any

type Update struct {
	Object  string  `json:"object"`
	Action  string  `json:"action"`
	Changes Changes `json:"changes"`
}

func (u *Update) Encode(actor string) (*string, error) {
	if u == nil {
		return nil, nil
	}
	raw, err := json.Marshal(struct {
		*Update
		Actor string `json:"actor"`
	}{u, actor})
	if err != nil {
		return nil, err
	}
	return new(string(raw)), nil
}

func Diff(before, after any) (Changes, error) {
	oldFields, err := fields(before)
	if err != nil {
		return nil, err
	}
	newFields, err := fields(after)
	if err != nil {
		return nil, err
	}
	return compare(oldFields, newFields), nil
}

func fields(value any) (map[string]any, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var object map[string]any
	err = decoder.Decode(&object)
	return object, err
}

func compare(before, after map[string]any) Changes {
	changes := Changes{}
	for key, old := range before {
		next, exists := after[key]
		if !exists {
			changes[key] = Changes{"from": old}
			continue
		}
		oldObject, wasObject := old.(map[string]any)
		newObject, isObject := next.(map[string]any)
		if wasObject && isObject {
			if nested := compare(oldObject, newObject); len(nested) > 0 {
				changes[key] = nested
			}
		} else if !reflect.DeepEqual(old, next) {
			changes[key] = Changes{"from": old, "to": next}
		}
	}
	for key, value := range after {
		if _, exists := before[key]; !exists {
			changes[key] = Changes{"to": value}
		}
	}
	return changes
}
