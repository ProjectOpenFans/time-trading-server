package agent

import (
	"context"
	"encoding/json"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
)

type buyerStateKey struct{}

func WithBuyerEditor(ctx context.Context, editor buyrequest.Editor) context.Context {
	return context.WithValue(ctx, buyerStateKey{}, editor)
}

func (r *Registry) registerBuyerTools() {
	empty := Schema{Type: "object", AdditionalProperties: new(false)}
	noArgs, _ := json.Marshal(empty)
	r.tools["get_target_seller"] = Tool{Parameters: noArgs, Run: func(ctx context.Context, _ Actor, raw string) (json.RawMessage, error) {
		if _, err := empty.NormalizeToolArguments(raw); err != nil {
			return nil, err
		}
		editor, ok := ctx.Value(buyerStateKey{}).(buyrequest.Editor)
		if !ok {
			return nil, ErrForbiddenToolCall
		}
		return json.Marshal(struct {
			Target *buyrequest.TargetSeller `json:"target_seller"`
		}{editor.TimeSelection.Target})
	}}
	number := Schema{Type: "integer", Minimum: new(json.Number("1"))}
	params := Schema{Type: "object", AdditionalProperties: new(false), Properties: map[string]Schema{
		buyrequest.Duration: number, buyrequest.Rate: number, buyrequest.Total: number,
		"basis": {Type: "array", Items: &Schema{Type: "string"}, MinItems: new(1), MaxItems: new(2)},
	}}
	schema, _ := json.Marshal(params)
	r.tools["preview_buy_pricing"] = Tool{Parameters: schema, Run: func(ctx context.Context, _ Actor, raw string) (json.RawMessage, error) {
		data, err := params.NormalizeToolArguments(raw)
		if err != nil {
			return nil, err
		}
		editor, ok := ctx.Value(buyerStateKey{}).(buyrequest.Editor)
		if !ok {
			return nil, ErrForbiddenToolCall
		}
		var in buyrequest.PricingInput
		if err := json.Unmarshal(data, &in); err != nil {
			return nil, ErrInvalidToolArgs
		}
		p, err := buyrequest.PreviewPricing(editor.Pricing, in, editor.TargetUserID != nil)
		if err != nil {
			return json.Marshal(map[string]string{"issue": "invalid_pricing", "field": err.Error()})
		}
		return json.Marshal(p)
	}}
}

type sellerRecordsKey struct{}
type sellerRecords struct {
	userID  int64
	Records []calendar.Availability `json:"availabilities"`
}

func WithSellerRecords(ctx context.Context, userID int64, records []calendar.Availability) context.Context {
	return context.WithValue(ctx, sellerRecordsKey{}, sellerRecords{userID, records})
}

func (r *Registry) registerSellerTool() {
	params := Schema{Type: "object", AdditionalProperties: new(false)}
	raw, _ := json.Marshal(params)
	r.tools["get_my_availability"] = Tool{RequiresUser: true, Parameters: raw, Run: func(ctx context.Context, actor Actor, args string) (json.RawMessage, error) {
		state, ok := ctx.Value(sellerRecordsKey{}).(sellerRecords)
		if actor.UserID <= 0 || !ok || state.userID != actor.UserID {
			return nil, ErrAuthenticationRequired
		}
		if _, err := params.NormalizeToolArguments(args); err != nil {
			return nil, err
		}
		return json.Marshal(state)
	}}
}
