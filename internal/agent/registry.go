package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"time-trading-server/internal/llm"
	"time-trading-server/internal/profile"
)

const selfProfile = "get_self_profile"

type Actor struct {
	UserID int64
}

type Tool struct {
	Parameters   json.RawMessage
	RequiresUser bool
	Run          func(context.Context, Actor, string) (json.RawMessage, error)
}

type Registry struct {
	tools map[string]Tool
}

type ProfileReader interface {
	GetByUserID(context.Context, int64) (profile.Profile, error)
}

func NewRegistry(profiles ProfileReader, now func() time.Time) *Registry {
	reg := &Registry{
		tools: map[string]Tool{
			"get_current_time": currentTimeTool(now),
			selfProfile:        selfProfileTool(profiles),
		},
	}
	reg.BindBuyRequests(nil)
	reg.registerBuyerTools()
	reg.registerSellerTool()
	reg.registerEditorCommand(PublishBuyRequest)
	reg.registerEditorCommand(SaveSellerProfile)
	return reg
}

func (r *Registry) ToolParameters() map[string]json.RawMessage {
	result := make(map[string]json.RawMessage, len(r.tools))
	for name, tool := range r.tools {
		result[name] = append(json.RawMessage(nil), tool.Parameters...)
	}
	return result
}

func (r *Registry) BindTool(name string, tool Tool) error {
	if name == "" || name == readSkill || !llm.ValidJSONObject(tool.Parameters) || tool.Run == nil {
		return fmt.Errorf("invalid tool definition %q", name)
	}
	tool.RequiresUser = tool.RequiresUser || r.tools[name].RequiresUser
	r.tools[name] = tool
	return nil
}

type selfProfileView struct {
	Nickname           string   `json:"nickname"`
	Bio                string   `json:"bio"`
	City               string   `json:"city"`
	Gender             string   `json:"gender"`
	Tags               []string `json:"tags"`
	ExpectedHourlyRate string   `json:"expected_hourly_rate,omitempty"`
}

func selfProfileTool(profiles ProfileReader) Tool {
	return Tool{
		Parameters:   json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		RequiresUser: true,
		Run: func(ctx context.Context, actor Actor, raw string) (json.RawMessage, error) {
			if actor.UserID <= 0 {
				return nil, ErrAuthenticationRequired
			}
			fields, err := ToolArguments(raw)
			if err != nil || len(fields) != 0 {
				return nil, ErrInvalidToolArgs
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if profiles == nil {
				return nil, ErrForbiddenToolCall
			}
			p, err := profiles.GetByUserID(ctx, actor.UserID)
			if err != nil {
				return nil, err
			}
			view := selfProfileView{Nickname: p.Nickname, Bio: p.Bio, City: p.City, Gender: p.Gender, Tags: p.Tags}
			if rate := p.ExpectedHourlyRateCents; rate != nil {
				view.ExpectedHourlyRate = fmt.Sprintf("%d.%02d 元/小时", *rate/100, *rate%100)
			}
			return json.Marshal(view)
		},
	}
}
