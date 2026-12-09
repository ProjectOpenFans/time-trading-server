package agentportal

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"strings"
	"sync"
	"testing/fstest"
	"time"
	"unicode"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/llm"
)

type workspace struct {
	root *os.Root
	mu   sync.Mutex
}

type sceneDoc struct {
	ID       string          `json:"id"`
	Config   json.RawMessage `json:"config"`
	Prompt   string          `json:"prompt"`
	Revision string          `json:"revision"`
}

type skillDoc struct {
	ID          string   `json:"id"`
	Description string   `json:"description"`
	Body        string   `json:"body"`
	Revision    string   `json:"revision"`
	UsedBy      []string `json:"used_by"`
}

type toolDescription struct {
	Description string `json:"description"`
}

type termGroup struct {
	Source string   `json:"source"`
	Scenes []string `json:"scenes,omitempty"`
	Terms  []struct {
		Path        string `json:"path"`
		Title       string `json:"title"`
		Description string `json:"description"`
	} `json:"terms"`
}

type inputExample struct {
	Title string          `json:"title"`
	Input json.RawMessage `json:"input"`
}

type inventory struct {
	InputExamples map[string][]inputExample `json:"input_examples,omitempty"`
	Scenes        []sceneDoc                `json:"scenes"`
	Skills        []skillDoc                `json:"skills"`
	Tools         []toolDoc                 `json:"tools"`
	Cases         []*sceneCase              `json:"cases"`
	Terms         []termGroup               `json:"terms"`
	SkillTool     llm.Function              `json:"skill_tool"`
	files         fstest.MapFS
	runtime       struct {
		InfraPrompt string                     `json:"infra_prompt"`
		Tools       map[string]toolDescription `json:"tools"`
		SkillTool   struct {
			Description   string `json:"description"`
			IDDescription string `json:"id_description"`
		} `json:"skill_tool"`
	}
}

type sceneHeader struct {
	ID         string   `json:"id"`
	PromptFile string   `json:"system_prompt"`
	Skills     []string `json:"skills"`
	Tools      []string `json:"tools"`
}

func header(id string, config json.RawMessage) (sceneHeader, error) {
	var h sceneHeader
	if err := json.Unmarshal(config, &h); err != nil || h.ID != id || !localPath(h.PromptFile) || strings.EqualFold(h.PromptFile, "agent.json") {
		return h, invalid("Agent ID 或提示词文件路径无效")
	}
	return h, nil
}

func localPath(name string) bool {
	return fs.ValidPath(name) && name != "." && !strings.ContainsAny(name, "\\:\x00")
}

func resourceID(id string) bool {
	return localPath(id) && !strings.Contains(id, "/") && !strings.HasPrefix(id, ".")
}

func embeddableID(id string) bool {
	if !resourceID(id) || strings.HasSuffix(id, ".") {
		return false
	}
	base, _, _ := strings.Cut(strings.ToUpper(id), ".")
	switch base {
	case "CON", "PRN", "AUX", "NUL":
		return false
	}
	if len(base) == 4 && (base[:3] == "COM" || base[:3] == "LPT") && base[3] >= '1' && base[3] <= '9' {
		return false
	}
	for _, r := range id {
		if !unicode.IsLetter(r) && !(r >= '0' && r <= '9') && !strings.ContainsRune("!#$%&()+,-.=@[]^_{}~ ", r) {
			return false
		}
	}
	return true
}

func version(parts ...[]byte) string {
	h := sha256.New()
	for _, data := range parts {
		sum := sha256.Sum256(data)
		h.Write(sum[:])
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func compareRevision(want, actual string) error {
	if want != actual {
		return conflict("文件已在磁盘上修改，请保留草稿并重新载入")
	}
	return nil
}

func absentResource(label, rev string) error {
	if rev != "" {
		return conflict(label + "已被移动或删除，请重新载入")
	}
	return missing(label + "不存在")
}

func (w *workspace) checkPath(name string) error {
	if !localPath(name) {
		return invalid("文件路径无效")
	}
	var prefix string
	for _, part := range strings.Split(name, "/") {
		prefix = path.Join(prefix, part)
		info, err := w.root.Lstat(prefix)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
			return invalid("不支持此文件类型或符号链接 " + prefix)
		}
	}
	return nil
}

func (w *workspace) readFile(name string) ([]byte, error) {
	if err := w.checkPath(name); err != nil {
		return nil, err
	}
	return w.root.ReadFile(name)
}

func (w *workspace) checkRevision(want string, names ...string) error {
	parts := make([][]byte, 0, len(names))
	for _, name := range names {
		data, err := w.readFile(name)
		if errors.Is(err, fs.ErrNotExist) {
			return conflict("文件已被移动或删除，请重新载入")
		}
		if err != nil {
			return err
		}
		parts = append(parts, data)
	}
	return compareRevision(want, version(parts...))
}

func (w *workspace) entries(dir string) ([]fs.DirEntry, error) {
	if err := w.checkPath(dir); err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(w.root.FS(), dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return entries, err
}

func (s *inventory) put(name string, data []byte) {
	s.files[name] = &fstest.MapFile{Data: data}
}

func (w *workspace) snapshot() (*inventory, error) {
	s := &inventory{Scenes: []sceneDoc{}, Skills: []skillDoc{}, Tools: []toolDoc{}, Cases: []*sceneCase{}, files: fstest.MapFS{
		"scenes": {Mode: fs.ModeDir | 0755}, "skills": {Mode: fs.ModeDir | 0755},
	}}
	runtime, err := w.readFile("runtime.json")
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(runtime, &s.runtime); err != nil {
		return nil, invalid("runtime.json 无效")
	}
	s.put("runtime.json", runtime)
	s.SkillTool = agent.SkillFunction(s.runtime.SkillTool.Description, s.runtime.SkillTool.IDDescription, []string{})
	s.Terms = []termGroup{}
	terms, err := w.readFile("portal/terms.json")
	if err == nil {
		if err := json.Unmarshal(terms, &s.Terms); err != nil {
			return nil, invalid("portal/terms.json · " + err.Error())
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	examples, err := w.readFile("portal/input-examples.json")
	if err == nil {
		if err := json.Unmarshal(examples, &s.InputExamples); err != nil {
			return nil, invalid("portal/input-examples.json · " + err.Error())
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	infra, err := w.readFile(s.runtime.InfraPrompt)
	if err != nil {
		return nil, err
	}
	s.put(s.runtime.InfraPrompt, infra)
	references := map[string][]string{}
	for _, kind := range []string{"scenes", "skills"} {
		entries, err := w.entries(kind)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			id := entry.Name()
			if entry.Type()&fs.ModeSymlink != 0 {
				return nil, invalid("资源目录包含符号链接 " + id)
			}
			if !entry.IsDir() {
				continue
			}
			if !resourceID(id) {
				return nil, invalid("资源 ID 无效 " + id)
			}
			dir := path.Join(kind, id)
			if kind == "skills" {
				filename := path.Join(dir, "SKILL.md")
				data, err := w.readFile(filename)
				if err != nil {
					return nil, err
				}
				desc, body, err := agent.SkillText(id, string(data))
				if err != nil {
					return nil, invalid(filename + " · " + err.Error())
				}
				s.put(filename, data)
				s.Skills = append(s.Skills, skillDoc{ID: id, Description: desc, Body: body, Revision: version(data), UsedBy: references[id]})
				continue
			}
			filename := path.Join(dir, "agent.json")
			config, err := w.readFile(filename)
			if err != nil {
				return nil, err
			}
			h, err := header(id, config)
			if err != nil {
				return nil, err
			}
			promptName := path.Join(dir, h.PromptFile)
			prompt, err := w.readFile(promptName)
			if err != nil {
				return nil, err
			}
			s.put(filename, config)
			s.put(promptName, prompt)
			for _, skill := range h.Skills {
				references[skill] = append(references[skill], id)
			}
			s.Scenes = append(s.Scenes, sceneDoc{ID: id, Config: config, Prompt: string(prompt), Revision: version(config, prompt)})
		}
	}
	if err := w.loadTools(s); err != nil {
		return nil, err
	}
	if err := w.loadCases(s); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *inventory) scene(id string) (sceneDoc, bool) {
	for _, doc := range s.Scenes {
		if doc.ID == id {
			return doc, true
		}
	}
	return sceneDoc{}, false
}

func (s *inventory) skill(id string) (skillDoc, bool) {
	for _, doc := range s.Skills {
		if doc.ID == id {
			return doc, true
		}
	}
	return skillDoc{}, false
}

func (s *inventory) tool(name string) (toolDoc, bool) {
	for _, doc := range s.Tools {
		if doc.Name == name {
			return doc, true
		}
	}
	return toolDoc{}, false
}

func (s *inventory) setScene(doc sceneDoc) (sceneHeader, error) {
	h, err := header(doc.ID, doc.Config)
	if err != nil {
		return h, err
	}
	dir := path.Join("scenes", doc.ID)
	s.put(path.Join(dir, "agent.json"), doc.Config)
	s.put(path.Join(dir, h.PromptFile), []byte(doc.Prompt))
	return h, nil
}

func skillSource(doc skillDoc) []byte {
	name, _ := json.Marshal(doc.ID)
	desc, _ := json.Marshal(doc.Description)
	return fmt.Appendf(nil, "---\nname: %s\ndescription: %s\n---\n\n%s\n", name, desc, strings.TrimRight(doc.Body, "\n"))
}

func (s *inventory) validate() error {
	_, err := agent.LoadCatalogFromFS(s.files, agent.NewRegistry(nil, time.Now))
	if err != nil {
		return invalid(err.Error())
	}
	return nil
}

func formatted(raw json.RawMessage) ([]byte, error) {
	var out bytes.Buffer
	if err := json.Indent(&out, bytes.TrimSpace(raw), "", "  "); err != nil {
		return nil, invalid("JSON 格式错误")
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

func (w *workspace) writeFile(name string, data []byte, create bool) error {
	if err := w.checkPath(name); err != nil {
		return err
	}
	dir := path.Dir(name)
	if err := w.root.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp := path.Join(dir, ".portal-"+rand.Text())
	mode := fs.FileMode(0644)
	if !create {
		info, err := w.root.Lstat(name)
		if err != nil {
			return err
		}
		mode = info.Mode().Perm()
	}
	f, err := w.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer w.root.Remove(tmp)
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if create {
		return w.root.Link(tmp, name)
	}
	return w.root.Rename(tmp, name)
}

func (w *workspace) createDir(dir string, files map[string][]byte) error {
	if !embeddableID(path.Base(dir)) {
		return invalid("此 ID 不能用作 Go 项目的资源目录名")
	}
	if err := w.checkPath(dir); err != nil {
		return err
	}
	if _, err := w.root.Lstat(dir); err == nil {
		return conflict("此 ID 已存在")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	parent := path.Dir(dir)
	if err := w.root.MkdirAll(parent, 0755); err != nil {
		return err
	}
	stage := ".portal-" + rand.Text()
	if err := w.root.Mkdir(stage, 0755); err != nil {
		return err
	}
	defer w.root.RemoveAll(stage)
	for name, data := range files {
		if err := w.root.WriteFile(path.Join(stage, name), data, 0644); err != nil {
			return err
		}
	}
	return w.root.Rename(stage, dir)
}

func (w *workspace) saveScene(s *inventory, id, part, rev string, config json.RawMessage, prompt *string) error {
	doc, exists := s.scene(id)
	if part == "create" {
		if exists {
			return conflict("Agent ID 已存在")
		}
		if prompt == nil {
			return invalid("需要提示词")
		}
		doc = sceneDoc{ID: id, Config: config, Prompt: *prompt}
	} else {
		if !exists {
			return absentResource("Agent", rev)
		}
		if err := compareRevision(rev, doc.Revision); err != nil {
			return err
		}
		switch part {
		case "prompt":
			if prompt == nil {
				return invalid("需要提示词")
			}
			doc.Prompt = *prompt
		case "settings":
			old, _ := header(id, doc.Config)
			next, err := header(id, config)
			if err != nil || old.PromptFile != next.PromptFile {
				return invalid("Agent ID 和提示词路径必须与原文件一致")
			}
			doc.Config = config
		}
	}
	h, err := s.setScene(doc)
	if err != nil {
		return err
	}
	if err = s.validate(); err != nil {
		return err
	}
	dir := path.Join("scenes", id)
	if part != "create" {
		if err := w.checkRevision(rev, path.Join(dir, "agent.json"), path.Join(dir, h.PromptFile)); err != nil {
			return err
		}
	}
	if part == "prompt" {
		return w.writeFile(path.Join(dir, h.PromptFile), []byte(doc.Prompt), false)
	}
	data, err := formatted(doc.Config)
	if err != nil {
		return err
	}
	if part == "create" {
		if h.PromptFile != "system.md" {
			return invalid("新建 Agent 使用 system.md 作为提示词文件")
		}
		return w.createDir(dir, map[string][]byte{"agent.json": data, "system.md": []byte(doc.Prompt)})
	}
	return w.writeFile(path.Join(dir, "agent.json"), data, false)
}

func (w *workspace) saveSkill(s *inventory, doc skillDoc, create bool) error {
	old, exists := s.skill(doc.ID)
	if create && exists {
		return conflict("Skill ID 已存在")
	}
	if !create && !exists {
		return absentResource("Skill ", doc.Revision)
	}
	if err := compareRevision(doc.Revision, old.Revision); err != nil {
		return err
	}
	dir := path.Join("skills", doc.ID)
	data := skillSource(doc)
	filename := path.Join(dir, "SKILL.md")
	s.put(filename, data)
	if err := s.validate(); err != nil {
		return err
	}
	if create {
		return w.createDir(dir, map[string][]byte{"SKILL.md": data})
	}
	if err := w.checkRevision(doc.Revision, filename); err != nil {
		return err
	}
	return w.writeFile(filename, data, false)
}

func (w *workspace) deleteAsset(s *inventory, kind, id, rev string) error {
	dir := path.Join(kind, id)
	var filenames []string
	switch kind {
	case "scenes":
		doc, ok := s.scene(id)
		if !ok {
			return absentResource("Agent", rev)
		}
		if err := compareRevision(rev, doc.Revision); err != nil {
			return err
		}
		h, err := header(id, doc.Config)
		if err != nil {
			return err
		}
		filenames = []string{path.Join(dir, "agent.json"), path.Join(dir, h.PromptFile)}
	case "skills":
		doc, ok := s.skill(id)
		if !ok {
			return absentResource("Skill ", rev)
		}
		if err := compareRevision(rev, doc.Revision); err != nil {
			return err
		}
		if len(doc.UsedBy) > 0 {
			return conflict("请先解除这些 Agent 的引用 · " + strings.Join(doc.UsedBy, "、"))
		}
		filenames = []string{path.Join(dir, "SKILL.md")}
	}
	for name := range s.files {
		if strings.HasPrefix(name, dir+"/") {
			delete(s.files, name)
		}
	}
	if err := s.validate(); err != nil {
		return err
	}
	if err := w.checkRevision(rev, filenames...); err != nil {
		return err
	}
	trash := ".portal-" + rand.Text()
	if err := w.root.Rename(dir, trash); err != nil {
		return err
	}
	if err := w.root.RemoveAll(trash); err != nil {
		log.Printf("clean up removed resource %s: %v", trash, err)
	}
	return nil
}
