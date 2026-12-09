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

func pricingToolParameters(basisOptions ...string) Schema {
	return Schema{Type: "object", AdditionalProperties: new(false), Properties: map[string]Schema{
		buyrequest.Duration: {Type: "integer", Minimum: new(json.Number("5")), Title: "服务时长", Description: "本次试算的整分钟数，至少 5 分钟。"},
		buyrequest.Rate:     {Type: "integer", Minimum: new(json.Number("100")), Title: "每小时价格", Description: "每小时报整元，接口单位为分。例如 100 元/小时填 10000。"},
		buyrequest.Total:    {Type: "integer", Minimum: new(json.Number("1")), Title: "预期总价", Description: "整次服务的预算，单位为分。例如 500 元填 50000。"},
		"basis": {
			Type: "array", Title: "计算依据", Description: "要指定计算依据时，填写 1 至 2 个不同的定价字段名。",
			Items: &Schema{Type: "string", Enum: basisOptions}, MinItems: new(1), MaxItems: new(2),
		},
	}}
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
	argumentShape := pricingToolParameters()
	schema, _ := json.Marshal(pricingToolParameters(buyrequest.Duration, buyrequest.Rate, buyrequest.Total))
	r.tools["preview_buy_pricing"] = Tool{Parameters: schema, Run: func(ctx context.Context, _ Actor, raw string) (json.RawMessage, error) {
		data, err := argumentShape.NormalizeToolArguments(raw)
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
	userID int64
	calendar.Rules
}

func WithSellerRecords(ctx context.Context, userID int64, rules calendar.Rules) context.Context {
	return context.WithValue(ctx, sellerRecordsKey{}, sellerRecords{userID, rules})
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

const PublishBuyRequest = "publish_buy_request"
const SaveSellerProfile = "save_seller_profile"

type editorCommandKey struct{}

type EditorCommand struct {
	name      string
	userID    int64
	Requested bool
}

func WithEditorCommand(ctx context.Context, name string, actor Actor) (context.Context, *EditorCommand) {
	command := &EditorCommand{name: name, userID: actor.UserID}
	return context.WithValue(ctx, editorCommandKey{}, command), command
}

func (r *Registry) registerEditorCommand(name string) {
	schema := Schema{Type: "object", AdditionalProperties: new(false)}
	params, _ := json.Marshal(schema)
	r.tools[name] = Tool{Parameters: params, Run: func(ctx context.Context, actor Actor, args string) (json.RawMessage, error) {
		if _, err := schema.NormalizeToolArguments(args); err != nil {
			return nil, err
		}
		command, ok := ctx.Value(editorCommandKey{}).(*EditorCommand)
		if !ok || command.name != name || command.userID != actor.UserID {
			return nil, ErrForbiddenToolCall
		}
		command.Requested = true
		return json.RawMessage(`{"status":"requested","execution":"after_validated_edits"}`), nil
	}}
}
