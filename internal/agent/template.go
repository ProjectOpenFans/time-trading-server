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
	referenceName      = regexp.MustCompile(`^([a-z][a-z0-9_]*):([a-z][a-z0-9_]*)$`)
)

type promptSection struct {
	name string
	line int
	text string
}

func markdownLines(source string) []string {
	return strings.Split(strings.ReplaceAll(source, "\r\n", "\n"), "\n")
}

func scanTemplate(file, source string, firstLine int, resolve func(string, string) (string, error)) (string, error) {
	var out strings.Builder
	for i, line := range markdownLines(source) {
		if i > 0 {
			out.WriteByte('\n')
		}
		for {
			literal, after, opened := strings.Cut(line, "{{")
			out.WriteString(literal)
			if !opened {
				break
			}
			reference, rest, closed := strings.Cut(after, "}}")
			if !closed {
				return "", fmt.Errorf("%s:%d: unclosed {{", file, firstLine+i)
			}
			name := referenceName.FindStringSubmatch(reference)
			if name == nil {
				return "", fmt.Errorf("%s:%d: invalid placeholder %q", file, firstLine+i, reference)
			}
			value, err := resolve(name[1], name[2])
			if err != nil {
				return "", fmt.Errorf("%s:%d: %w", file, firstLine+i, err)
			}
			out.WriteString(value)
			line = rest
		}
	}
	return out.String(), nil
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
		if !slices.Contains(required, name) || seen[name] {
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
		section.text = strings.Join(lines[section.line:end], "\n")
		expected := ""
		switch section.name {
		case "skills":
			expected = "available_skills"
		case "scene":
			expected = "scene_prompt"
		}
		found := false
		_, err := scanTemplate(file, section.text, section.line+1, func(namespace, name string) (string, error) {
			if namespace != "runtime" || name != expected || found {
				return "", fmt.Errorf("unexpected placeholder %s:%s in %s", namespace, name, section.name)
			}
			found = true
			return "", nil
		})
		if err != nil {
			return nil, err
		}
		if expected != "" && !found {
			return nil, fmt.Errorf("%s:%d: missing runtime:%s", file, section.line, expected)
		}
		section.text = strings.TrimSpace(section.text)
		if section.text == "" {
			return nil, fmt.Errorf("%s:%d: empty section %q", file, section.line, section.name)
		}
	}
	return sections, nil
}

func compileScenePrompt(file, source string, reg *Registry) (string, []string, error) {
	var preloads []string
	prompt, err := scanTemplate(file, source, 1, func(namespace, name string) (string, error) {
		if namespace != "ctx" || reg.providers[name] == nil {
			return "", fmt.Errorf("unknown context reference %s:%s", namespace, name)
		}
		if !slices.Contains(preloads, name) {
			preloads = append(preloads, name)
		}
		return "preloaded_context." + name, nil
	})
	return strings.TrimSpace(prompt), preloads, err
}

func assemblePrompt(sections []promptSection, scenePrompt string, config sceneConfig, skills map[string]skill) (string, error) {
	var blocks []string
	for _, section := range sections {
		block := section.text
		switch section.name {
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
			if config.Output.Type != "json_object" {
				continue
			}
		}
		blocks = append(blocks, block)
	}
	return strings.TrimRight(strings.Join(blocks, "\n\n"), " \t\r\n"), nil
}
