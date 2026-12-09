package agentportal

import (
	"context"
	"encoding/json"
	"path"
	"strings"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
)

type sceneCase struct {
	ID       string   `json:"id"`
	SceneID  string   `json:"scene_id"`
	Title    string   `json:"title"`
	Question string   `json:"question"`
	Tools    []string `json:"tools"`
	clock    time.Time
	actor    agent.Actor
	history  []json.RawMessage
	snapshot json.RawMessage
	withData func(context.Context) context.Context
}

type caseTurn struct {
	*sceneCase
	History  []json.RawMessage `json:"history"`
	Snapshot json.RawMessage   `json:"snapshot"`
}

func (c *sceneCase) start(singleTurn bool) *caseTurn {
	if c == nil {
		return nil
	}
	history := c.history
	if singleTurn || history == nil {
		history = []json.RawMessage{}
	}
	return &caseTurn{sceneCase: c, History: history, Snapshot: c.snapshot}
}

func (w *workspace) loadCases(s *inventory) error {
	entries, err := w.entries("portal/cases")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || entry.IsDir() {
			continue
		}
		file := path.Join("portal/cases", entry.Name())
		data, err := w.readFile(file)
		if err != nil {
			return err
		}
		c, err := readCase(id, data)
		if err != nil {
			return invalid(file + " · " + err.Error())
		}
		if _, exists := s.scene(c.SceneID); exists {
			s.Cases = append(s.Cases, c)
		}
	}
	return nil
}

func readCase(id string, raw []byte) (*sceneCase, error) {
	var file struct {
		SceneID     string                     `json:"scene_id"`
		Title       string                     `json:"title"`
		Question    string                     `json:"question"`
		Clock       time.Time                  `json:"clock"`
		UserID      int64                      `json:"user_id"`
		History     []json.RawMessage          `json:"history"`
		Snapshot    json.RawMessage            `json:"snapshot"`
		ToolResults map[string]json.RawMessage `json:"tool_results"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, err
	}
	if !resourceID(id) || file.Title == "" || file.Question == "" || file.Clock.IsZero() || file.UserID <= 0 || !llm.ValidJSONObject(file.Snapshot) {
		return nil, invalid("业务回合缺少名称、提问、时钟、身份或快照")
	}
	snapshot, err := json.Marshal(file.Snapshot)
	if err != nil {
		return nil, err
	}
	c := &sceneCase{ID: id, SceneID: file.SceneID, Title: file.Title, Question: file.Question, Tools: []string{"get_current_time"},
		clock: file.Clock, actor: agent.Actor{UserID: file.UserID}, history: file.History, snapshot: snapshot}
	var state struct {
		ServerTime time.Time `json:"server_time"`
		Cards      []struct {
			Data json.RawMessage `json:"data"`
		} `json:"current_state"`
	}
	if err := json.Unmarshal(snapshot, &state); err != nil || !state.ServerTime.Equal(file.Clock) {
		return nil, invalid("快照时间应与业务回合时钟一致")
	}
	if file.SceneID == "booking-negotiation" {
		return c, nil
	}
	if len(state.Cards) != 1 {
		return nil, invalid("编辑回合需要一张当前状态卡")
	}
	switch file.SceneID {
	case "buy-request-editor":
		var editor buyrequest.Editor
		if err := json.Unmarshal(state.Cards[0].Data, &editor); err != nil {
			return nil, err
		}
		var lookup struct {
			Target json.RawMessage `json:"target_seller"`
		}
		if err := json.Unmarshal(file.ToolResults["get_target_seller"], &lookup); err != nil || lookup.Target == nil {
			return nil, invalid("缺少 get_target_seller 的业务回合结果")
		}
		if err := json.Unmarshal(lookup.Target, &editor.TimeSelection.Target); err != nil {
			return nil, err
		}
		target := editor.TimeSelection.Target
		if (target == nil) != (editor.TargetUserID == nil) || (target != nil && target.UserID != *editor.TargetUserID) {
			return nil, invalid("get_target_seller 结果与页面选定的卖家不一致")
		}
		c.Tools = append(c.Tools, "get_target_seller", "preview_buy_pricing", agent.PublishBuyRequest)
		c.withData = func(ctx context.Context) context.Context {
			ctx, _ = agent.WithEditorCommand(ctx, agent.PublishBuyRequest, c.actor)
			return agent.WithBuyerEditor(ctx, editor)
		}
	case "seller-profile-editor":
		var rules calendar.Rules
		if err := json.Unmarshal(file.ToolResults["get_my_availability"], &rules); err != nil || rules.Availabilities == nil || rules.DateOverrides == nil {
			return nil, invalid("缺少 get_my_availability 的公开排班或日期例外")
		}
		c.Tools = append(c.Tools, "get_my_availability", agent.SaveSellerProfile)
		c.withData = func(ctx context.Context) context.Context {
			ctx, _ = agent.WithEditorCommand(ctx, agent.SaveSellerProfile, c.actor)
			return agent.WithSellerRecords(ctx, c.actor.UserID, rules)
		}
	default:
		return nil, invalid("未知的业务回合场景 " + file.SceneID)
	}
	return c, nil
}
