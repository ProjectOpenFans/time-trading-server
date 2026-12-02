package negotiation

import (
	"context"
	"encoding/json"
	"errors"

	"time-trading-server/internal/agent"
)

const sceneID = "a2a-negotiation"

func WithAgents(runtime *agent.Runtime, buyerID, sellerID int64) Negotiator {
	return Negotiator{
		Run: func(ctx context.Context, side Side, history []json.RawMessage, input string) (BrokerReply, error) {
			actor := agent.Actor{UserID: buyerID}
			if side == Seller {
				actor.UserID = sellerID
			}
			var skills []string
			result, err := runtime.RunObserved(ctx, sceneID, actor, history, input, func(o agent.Observation) {
				switch o.Event.Kind {
				case "skill_load", "skill_reload", "skill_reuse":
					if o.Err == nil {
						skills = append(skills, o.Event.Name)
					}
				}
			})
			var contract *agent.ContractError
			if errors.As(err, &contract) && errors.Is(err, agent.ErrInvalidOutput) {
				return BrokerReply{}, &OutputError{Detail: contract.Error()}
			}
			if err != nil {
				return BrokerReply{}, err
			}
			return BrokerReply{Output: result.Output.JSON, NewMessages: result.NewMessages, SkillsRead: skills}, nil
		},
	}
}
