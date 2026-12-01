package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"time-trading-server/internal/llm"
	"time-trading-server/internal/profile"
)

const selfProfile = "get_self_profile"

type Actor struct {
	UserID int64
}

type contextProvider func(context.Context, Actor) (json.RawMessage, string, error)

type Tool struct {
	Parameters   json.RawMessage
	RequiresUser bool
	Run          func(context.Context, Actor, string) (json.RawMessage, error)
}

type Registry struct {
	providers        map[string]contextProvider
	tools            map[string]Tool
	privateProviders map[string]bool
}

type ProfileReader interface {
	GetByUserID(context.Context, int64) (profile.Profile, error)
}

func NewRegistry(profiles ProfileReader, now func() time.Time) *Registry {
	reg := &Registry{
		providers:        map[string]contextProvider{selfProfile: selfProfileProvider(profiles)},
		tools:            map[string]Tool{"get_current_time": currentTimeTool(now)},
		privateProviders: map[string]bool{selfProfile: true},
	}
	reg.BindBuyRequests(nil)
	reg.registerBuyerTools()
	reg.registerSellerTool()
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
	if name == "" || name == readSkill || r.providers[name] != nil || !llm.ValidJSONObject(tool.Parameters) || tool.Run == nil {
		return fmt.Errorf("invalid tool definition %q", name)
	}
	tool.RequiresUser = tool.RequiresUser || r.tools[name].RequiresUser
	r.tools[name] = tool
	return nil
}

type selfProfileView struct {
	Status             string   `json:"status"`
	Nickname           string   `json:"nickname"`
	Bio                string   `json:"bio"`
	City               string   `json:"city"`
	Gender             string   `json:"gender"`
	Tags               []string `json:"tags"`
	ExpectedHourlyRate string   `json:"expected_hourly_rate,omitempty"`
}

func selfProfileProvider(profiles ProfileReader) contextProvider {
	return func(ctx context.Context, actor Actor) (json.RawMessage, string, error) {
		p, err := profiles.GetByUserID(ctx, actor.UserID)
		if errors.Is(err, profile.ErrNotFound) {
			return json.RawMessage(`{"status":"not_set"}`), "not_set", nil
		}
		if err != nil {
			return nil, "", err
		}
		view := selfProfileView{Status: "set", Nickname: p.Nickname, Bio: p.Bio, City: p.City, Gender: p.Gender, Tags: p.Tags}
		if rate := p.ExpectedHourlyRateCents; rate != nil {
			view.ExpectedHourlyRate = fmt.Sprintf("%d.%02d 元/小时", *rate/100, *rate%100)
		}
		raw, err := json.Marshal(view)
		return raw, view.Status, err
	}
}
