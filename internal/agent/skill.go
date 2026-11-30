package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/goccy/go-yaml"

	"time-trading-server/internal/llm"
)

type skill struct {
	Name        string `yaml:"name" xml:"name"`
	Description string `yaml:"description" xml:"description"`
	body        string
}

type skillResult struct {
	SkillID string `json:"skill_id"`
	Status  string `json:"status"`
	Content string `json:"content,omitempty"`
	Message string `json:"message,omitempty"`
	Note    string `json:"note,omitempty"`
}

func (s skillResult) jsonContent() json.RawMessage {
	raw, _ := json.Marshal(s)
	return raw
}

func (s skillResult) message(callID string) json.RawMessage {
	return llm.NewToolMessage(callID, string(s.jsonContent()))
}

type skillLoad struct {
	index   int
	callID  string
	skillID string
}

func pairedSkillLoads(messages []json.RawMessage) []skillLoad {
	var loads []skillLoad
	pending := make(map[string]string)
	for i, raw := range messages {
		var message struct {
			Role      string          `json:"role"`
			ToolCalls []llm.ToolCall  `json:"tool_calls"`
			CallID    string          `json:"tool_call_id"`
			Content   json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(raw, &message); err != nil {
			clear(pending)
			continue
		}
		if message.Role != "tool" {
			clear(pending)
		}
		switch message.Role {
		case "assistant":
			for _, call := range message.ToolCalls {
				if call.Type == "function" && call.Function.Name == readSkill && call.ID != "" {
					if id, err := skillArgument(call.Function.Arguments); err == nil {
						pending[call.ID] = id
					}
				}
			}
		case "tool":
			id, ok := pending[message.CallID]
			if !ok {
				continue
			}
			delete(pending, message.CallID)
			var content string
			var result skillResult
			if json.Unmarshal(message.Content, &content) == nil && json.Unmarshal([]byte(content), &result) == nil && result.SkillID == id && result.Status == "loaded" && result.Content != "" {
				loads = append(loads, skillLoad{i, message.CallID, id})
			}
		}
	}
	return loads
}

func projectMessagesForModel(messages []json.RawMessage, note string) []json.RawMessage {
	view := make([]json.RawMessage, len(messages))
	seen := make(map[string]bool)
	loads := pairedSkillLoads(messages)
	for _, load := range slices.Backward(loads) {
		if seen[load.skillID] {
			view[load.index] = skillResult{SkillID: load.skillID, Status: "superseded", Note: note}.message(load.callID)
		}
		seen[load.skillID] = true
	}
	for i, raw := range messages {
		if view[i] == nil {
			view[i] = bytes.Clone(raw)
		}
	}
	return view
}

func SkillText(id, source string) (description, body string, err error) {
	s, err := parseSkill(id, source)
	return s.Description, s.body, err
}

func parseSkill(id, source string) (skill, error) {
	lines := markdownLines(source)
	if lines[0] != "---" {
		return skill{}, fmt.Errorf("missing YAML frontmatter")
	}
	end := slices.Index(lines[1:], "---")
	if end < 0 {
		return skill{}, fmt.Errorf("unterminated YAML frontmatter")
	}
	var s skill
	header := strings.Join(lines[1:end+1], "\n")
	if err := yaml.NewDecoder(strings.NewReader(header), yaml.DisallowUnknownField()).Decode(&s); err != nil {
		return skill{}, err
	}
	s.body = strings.TrimSpace(strings.Join(lines[end+2:], "\n"))
	if s.Name != id || strings.TrimSpace(s.Description) == "" || s.body == "" {
		return skill{}, fmt.Errorf("skill name must match %q and description and body must be nonempty", id)
	}
	return s, nil
}
