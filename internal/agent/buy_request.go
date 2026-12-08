package agent

import (
	"context"
	"encoding/json"
	"errors"

	"time-trading-server/internal/buyrequest"
)

const publishedBuyRequest = "get_published_buy_request"

func (r *Registry) BindBuyRequests(requests *buyrequest.Service) {
	schema := Schema{
		Type: "object",
		Properties: map[string]Schema{
			"id": {
				Type: "integer", Title: "已发布买单编号", Description: "当前买家已发布的买单 ID，填正整数。",
				Minimum: new(json.Number("1")), Maximum: new(json.Number("9223372036854775807")),
			},
		},
		Required:             []string{"id"},
		AdditionalProperties: new(false),
	}
	parameters, _ := json.Marshal(schema)
	r.tools[publishedBuyRequest] = Tool{
		RequiresUser: true,
		Parameters:   parameters,
		Run: func(ctx context.Context, actor Actor, raw string) (json.RawMessage, error) {
			if actor.UserID <= 0 {
				return nil, ErrAuthenticationRequired
			}
			normalized, err := schema.NormalizeToolArguments(raw)
			if err != nil {
				return nil, err
			}
			var args struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal(normalized, &args); err != nil {
				return nil, ErrInvalidToolArgs
			}
			if requests == nil {
				return nil, ErrForbiddenToolCall
			}
			material, err := requests.PublishedForBroker(ctx, actor.UserID, args.ID)
			if errors.Is(err, buyrequest.ErrNotFound) {
				return json.RawMessage(`{"buy_request":null}`), nil
			}
			if err != nil {
				return nil, err
			}
			return json.Marshal(struct {
				Request buyrequest.BuyRequest `json:"buy_request"`
			}{material})
		},
	}
}
