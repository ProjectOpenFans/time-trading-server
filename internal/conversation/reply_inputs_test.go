package conversation

import (
	"context"
	"encoding/json"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/llm"
)

func (s *Service) replyHistory(ctx context.Context, actor Actor, id, inputID int64) (replyState, []json.RawMessage, error) {
	state, history, err := s.readReplyInputs(ctx, actor, id, inputID)
	if err != nil || state.snapshot == nil {
		return state, history, err
	}
	catalog, err := agent.LoadCatalog(agent.NewRegistry(nil, s.now))
	if err != nil {
		return state, nil, err
	}
	var messages []json.RawMessage
	model := chatModel(func(_ context.Context, req llm.Request) (llm.Result, error) {
		messages = req.Messages[1 : len(req.Messages)-1]
		return modelAnswer(`{"reply":"已核对。"}`), nil
	})
	sceneID := "buy-request-editor"
	if len(state.cards) > 0 && state.cards[0].Type == "seller_profile" {
		sceneID = "seller-profile-editor"
	}
	_, err = agent.NewRuntime(catalog, model).RunWithSnapshot(ctx, sceneID, agent.Actor{UserID: actor.UserID}, history, state.snapshot, "核对面板", nil)
	return state, messages, err
}
