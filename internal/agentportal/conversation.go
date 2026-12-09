package agentportal

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/llm"
)

type chatSetup struct {
	SceneID        string              `json:"scene_id"`
	CaseID         string              `json:"case_id,omitempty"`
	Scene          *sceneDoc           `json:"scene,omitempty"`
	Skills         []skillDoc          `json:"skills,omitempty"`
	Proposals      []string            `json:"proposals,omitempty"`
	Selections     map[string][]string `json:"selections,omitempty"`
	FixtureDrafts  map[string][]sample `json:"fixture_drafts,omitempty"`
	ProposalDrafts []proposalInput     `json:"proposal_drafts,omitempty"`
}

type conversation struct {
	id      string
	input   agent.Schema
	catalog *agent.Catalog
	banks   map[string]*sampleBank
	gate    chan struct{}
	history []json.RawMessage
	fixed   *caseTurn
}

func setJSONField(raw json.RawMessage, name string, value any) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	fields[name] = data
	return json.Marshal(fields)
}

func trialTools(s *inventory, enabled []string, setup chatSetup) (map[string]toolDoc, error) {
	tools := make(map[string]toolDoc, len(s.Tools))
	for _, tool := range s.Tools {
		tools[tool.Name] = tool
	}
	for name, samples := range setup.FixtureDrafts {
		tool, ok := tools[name]
		if !ok || tool.Proposed || !slices.Contains(enabled, name) {
			return nil, invalid("样例草稿对应的正式工具未启用 " + name)
		}
		tool.Samples = samples
		tools[name] = tool
	}
	seen := make(map[string]bool, len(setup.ProposalDrafts))
	for _, draft := range setup.ProposalDrafts {
		tool, err := draft.document()
		if err != nil {
			return nil, err
		}
		existing, ok := tools[tool.Name]
		if seen[tool.Name] || (ok && !existing.Proposed) || !slices.Contains(setup.Proposals, tool.Name) {
			return nil, invalid("提案草稿重名或未选入本次试聊 " + tool.Name)
		}
		seen[tool.Name] = true
		tools[tool.Name] = tool
	}
	return tools, nil
}

func prepareConversation(s *inventory, input chatSetup, clock time.Time) (*conversation, string, error) {
	if !resourceID(input.SceneID) {
		return nil, "", invalid("请选择有效的 Agent")
	}
	doc, exists := s.scene(input.SceneID)
	if input.Scene != nil {
		if input.Scene.ID != input.SceneID {
			return nil, "", invalid("草稿与当前 Agent ID 不一致")
		}
		doc = *input.Scene
	} else if !exists {
		return nil, "", missing("Agent 不存在")
	}
	h, err := s.setScene(doc)
	if err != nil {
		return nil, "", err
	}
	for _, skill := range input.Skills {
		if !resourceID(skill.ID) {
			return nil, "", invalid("Skill ID 无效")
		}
		s.put(path.Join("skills", skill.ID, "SKILL.md"), skillSource(skill))
	}
	if err = s.validate(); err != nil {
		return nil, "", err
	}

	var fixed *sceneCase
	if input.CaseID != "" {
		for _, c := range s.Cases {
			if c.ID == input.CaseID && c.SceneID == doc.ID {
				fixed = c
				break
			}
		}
		if fixed == nil {
			return nil, "", invalid("当前 Agent 没有此业务回合 " + input.CaseID)
		}
		clock = fixed.clock
	}
	reg := agent.NewRegistry(nil, func() time.Time { return clock })
	tools, err := trialTools(s, h.Tools, input)
	if err != nil {
		return nil, "", err
	}
	names := slices.Clone(h.Tools)
	for _, name := range input.Proposals {
		tool, ok := tools[name]
		if !ok || !tool.Proposed || slices.Contains(names, name) {
			return nil, "", invalid("无效或重复的试用提案 " + name)
		}
		names = append(names, name)
		s.runtime.Tools[name] = toolDescription{Description: tool.Description}
	}
	for name := range input.Selections {
		if !slices.Contains(names, name) {
			return nil, "", invalid("样例对应的工具未启用 " + name)
		}
	}
	banks := map[string]*sampleBank{}
	for _, name := range names {
		if fixed != nil && slices.Contains(fixed.Tools, name) {
			if len(input.Selections[name]) > 0 || input.FixtureDrafts[name] != nil {
				return nil, "", invalid("此工具使用固定业务回合的数据 " + name)
			}
			continue
		}
		if name == "get_current_time" && len(input.Selections[name]) == 0 {
			continue
		}
		tool, ok := tools[name]
		if !ok {
			return nil, "", invalid("未知的工具 " + name)
		}
		bank, err := indexSamples(tool)
		if err != nil {
			return nil, "", err
		}
		if err = bank.selectSamples(input.Selections[name]); err != nil {
			return nil, "", err
		}
		if err = reg.BindTool(name, agent.Tool{Parameters: tool.Parameters, Run: bank.run}); err != nil {
			return nil, "", invalid(err.Error())
		}
		banks[name] = bank
	}
	if len(input.Proposals) > 0 {
		runtime, err := setJSONField(s.files["runtime.json"].Data, "tools", s.runtime.Tools)
		if err != nil {
			return nil, "", err
		}
		s.put("runtime.json", runtime)
		doc.Config, err = setJSONField(doc.Config, "tools", names)
		if err != nil {
			return nil, "", err
		}
		if _, err = s.setScene(doc); err != nil {
			return nil, "", err
		}
	}
	catalog, err := agent.LoadCatalogFromFS(s.files, reg)
	if err != nil {
		return nil, "", invalid(err.Error())
	}
	prompt := catalog.SystemPrompt
	if fixed != nil {
		prompt = catalog.SnapshotSystemPrompt
	}
	system, err := prompt(doc.ID)
	if err != nil {
		return nil, "", err
	}
	def, err := catalog.Definition(doc.ID)
	if err != nil {
		return nil, "", err
	}
	if fixed != nil && def.Input.Type != "string" {
		return nil, "", invalid("固定业务回合需要文本输入")
	}
	return &conversation{id: doc.ID, input: def.Input, catalog: catalog, banks: banks, gate: make(chan struct{}, 1), fixed: fixed.start(catalog.IsSingleTurn(doc.ID))}, system, nil
}

type step struct {
	Kind       string          `json:"kind"`
	Name       string          `json:"name"`
	Status     string          `json:"status"`
	CallID     string          `json:"call_id,omitempty"`
	Arguments  json.RawMessage `json:"arguments,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	Sample     string          `json:"sample,omitempty"`
	Request    any             `json:"request,omitempty"`
	Response   *llm.Result     `json:"response,omitempty"`
	DurationMS int64           `json:"duration_ms"`
	Error      string          `json:"error,omitempty"`
}

type recorder struct {
	client agent.Completer
	banks  map[string]*sampleBank
	steps  []step
}

func (r *recorder) Complete(ctx context.Context, req llm.Request) (llm.Result, error) {
	start := time.Now()
	event := step{Kind: "model", Name: req.Model, Status: "ok", Request: req}
	if client, ok := r.client.(*llm.Client); ok {
		if payload, err := client.RequestBody(req); err == nil {
			event.Request = payload
		}
	}
	var result llm.Result
	err := llm.ErrNotConfigured
	if r.client != nil {
		result, err = r.client.Complete(ctx, req)
	}
	event.DurationMS = time.Since(start).Milliseconds()
	if result.Model != "" {
		event.Name = result.Model
	}
	if len(result.Choices) > 0 || result.Usage != nil {
		event.Response = &result
	}
	if err != nil {
		event.Status = "error"
		event.Error = classify(err).Message
	}
	r.steps = append(r.steps, event)
	return result, err
}

func asJSON(value string) json.RawMessage {
	if json.Valid([]byte(value)) {
		return json.RawMessage(value)
	}
	raw, _ := json.Marshal(value)
	return raw
}

func (r *recorder) observe(o agent.Observation) {
	event := step{Kind: o.Event.Kind, Name: o.Event.Name, Status: o.Event.Status, CallID: o.Event.ToolCallID, Result: o.Result, DurationMS: o.Elapsed.Milliseconds()}
	if o.Event.ToolCallID != "" {
		event.Arguments = asJSON(o.Arguments)
	}
	if o.Err != nil {
		event.Status = "error"
		event.Error = classify(o.Err).Message
	} else if bank := r.banks[o.Event.Name]; bank != nil {
		if example, err := bank.lookup(o.Arguments); err == nil {
			event.Sample = example.Name
		}
	}
	r.steps = append(r.steps, event)
}

type turnReply struct {
	Valuation  any           `json:"valuation,omitempty"`
	Output     *agent.Output `json:"output,omitempty"`
	Steps      []step        `json:"steps"`
	DurationMS int64         `json:"duration_ms"`
}

func (c *conversation) run(ctx context.Context, client agent.Completer, message string) (turnReply, error) {
	started := time.Now()
	select {
	case <-ctx.Done():
		return turnReply{}, ctx.Err()
	case c.gate <- struct{}{}:
	}
	defer func() { <-c.gate }()
	record := recorder{client: client, banks: c.banks, steps: []step{}}
	runtime := agent.NewRuntime(c.catalog, &record)
	actor := agent.Actor{}
	if !c.catalog.AllowsAnonymous(c.id) {
		actor.UserID = 1
	}
	var result agent.RunResult
	var err error
	if fixed := c.fixed; fixed != nil {
		if fixed.withData != nil {
			ctx = fixed.withData(ctx)
		}
		result, err = runtime.RunWithSnapshot(ctx, c.id, fixed.actor, fixed.History, fixed.Snapshot, message, record.observe)
	} else {
		result, err = runtime.RunObserved(ctx, c.id, actor, c.history, message, record.observe)
	}
	reply := turnReply{Steps: record.steps, DurationMS: time.Since(started).Milliseconds()}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		if len(reply.Steps) == 0 || reply.Steps[len(reply.Steps)-1].Status != "error" {
			reply.Steps = append(reply.Steps, step{Kind: "runtime", Name: "本轮执行", Status: "error", Error: classify(err).Message})
		}
		return reply, err
	}
	if c.fixed == nil && !c.catalog.IsSingleTurn(c.id) {
		c.history = append(c.history, result.NewMessages...)
	}
	reply.Output = &result.Output
	reply.Valuation = trialValuation(c.id, message, result.Output.JSON)
	return reply, nil
}

func trialValuation(scene, message string, raw json.RawMessage) any {
	switch scene {
	case "hourly-valuation":
		var input agent.HourlyValuationInput
		var output agent.HourlyValuationOutput
		if json.Unmarshal([]byte(message), &input) == nil && json.Unmarshal(raw, &output) == nil {
			var city string
			if input.City != nil {
				city = *input.City
			}
			if quote, err := output.Quote(city); err == nil {
				return quote
			}
		}
	case "need-valuation":
		var input agent.NeedValuationInput
		var output agent.NeedValuationOutput
		if json.Unmarshal([]byte(message), &input) == nil && json.Unmarshal(raw, &output) == nil {
			if quote, err := output.Quote(input); err == nil {
				return quote
			}
		}
	}
	return nil
}
