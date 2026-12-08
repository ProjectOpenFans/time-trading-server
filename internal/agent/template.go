package agent

import (
	"encoding/xml"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	sectionMarker      = regexp.MustCompile(`^<!--\s*section:\s*([a-zA-Z0-9_-]+)\s*-->$`)
	sectionMarkerStart = regexp.MustCompile(`<!--\s*section\b`)
	referenceName      = regexp.MustCompile(`^[a-z][a-z0-9_]*:[a-z][a-z0-9_]*$`)
)

type promptSection struct {
	name string
	line int
	text string
}

func markdownLines(source string) []string {
	return strings.Split(strings.ReplaceAll(source, "\r\n", "\n"), "\n")
}

func validatePlaceholders(file string, section promptSection, lines []string) error {
	var expected string
	switch section.name {
	case "skills":
		expected = "runtime:available_skills"
	case "scene":
		expected = "runtime:scene_prompt"
	}
	found := false
	for i, line := range lines {
		lineNumber := section.line + 1 + i
		for {
			_, after, opened := strings.Cut(line, "{{")
			if !opened {
				break
			}
			reference, rest, closed := strings.Cut(after, "}}")
			if !closed {
				return fmt.Errorf("%s:%d: unclosed {{", file, lineNumber)
			}
			if !referenceName.MatchString(reference) {
				return fmt.Errorf("%s:%d: invalid placeholder %q", file, lineNumber, reference)
			}
			if reference != expected || found {
				return fmt.Errorf("%s:%d: unexpected placeholder %s in %s", file, lineNumber, reference, section.name)
			}
			found = true
			line = rest
		}
	}
	if expected != "" && !found {
		return fmt.Errorf("%s:%d: missing %s", file, section.line, expected)
	}
	return nil
}

func parseInfra(file, source string) ([]promptSection, error) {
	required := []string{"guardrails", "tools", "skills", "scene", "json_output"}
	lines := markdownLines(source)
	var sections []promptSection
	seen := make(map[string]bool)
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		match := sectionMarker.FindStringSubmatch(trimmed)
		if match == nil {
			if sectionMarkerStart.MatchString(line) {
				return nil, fmt.Errorf("%s:%d: malformed section marker", file, index+1)
			}
			if len(sections) == 0 && trimmed != "" {
				return nil, fmt.Errorf("%s:%d: text outside a section", file, index+1)
			}
			continue
		}
		name := match[1]
		if (name != "editor_history" && !slices.Contains(required, name)) || seen[name] {
			return nil, fmt.Errorf("%s:%d: unknown or duplicate section %q", file, index+1, name)
		}
		seen[name] = true
		sections = append(sections, promptSection{name: name, line: index + 1})
	}
	for _, name := range required {
		if !seen[name] {
			return nil, fmt.Errorf("%s:%d: missing section %q", file, len(lines), name)
		}
	}
	for index := range sections {
		section := &sections[index]
		end := len(lines)
		if index+1 < len(sections) {
			end = sections[index+1].line - 1
		}
		body := lines[section.line:end]
		if err := validatePlaceholders(file, *section, body); err != nil {
			return nil, err
		}
		section.text = strings.TrimSpace(strings.Join(body, "\n"))
		if section.text == "" {
			return nil, fmt.Errorf("%s:%d: empty section %q", file, section.line, section.name)
		}
	}
	return sections, nil
}

func normalizePrompt(source string) string {
	return strings.TrimSpace(strings.ReplaceAll(source, "\r\n", "\n"))
}

func assemblePrompt(sections []promptSection, scenePrompt string, config sceneConfig, skills map[string]skill) (string, error) {
	var blocks []string
	for _, section := range sections {
		block := section.text
		switch section.name {
		case "editor_history":
			if !config.EditorHistory {
				continue
			}
		case "tools":
			if len(config.Tools)+len(config.Skills) == 0 {
				continue
			}
		case "skills":
			if len(config.Skills) == 0 {
				continue
			}
			list := struct {
				XMLName xml.Name `xml:"available_skills"`
				Skills  []skill  `xml:"skill"`
			}{}
			for _, id := range config.Skills {
				list.Skills = append(list.Skills, skills[id])
			}
			data, err := xml.MarshalIndent(list, "", "  ")
			if err != nil {
				return "", err
			}
			block = strings.Replace(block, "{{runtime:available_skills}}", string(data), 1)
		case "scene":
			block = strings.Replace(block, "{{runtime:scene_prompt}}", scenePrompt, 1)
		case "json_output":
			if config.Output.Type != "object" {
				continue
			}
		}
		blocks = append(blocks, block)
	}
	return strings.TrimRight(strings.Join(blocks, "\n\n"), " \t\r\n"), nil
}
