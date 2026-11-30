package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
)

type Client struct {
	runtime *Runtime
	actor   Actor
}

func (r *Runtime) ForActor(actor Actor) *Client {
	return &Client{runtime: r, actor: actor}
}

func (d Definition) Signature() (string, error) {
	raw, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}

func callAgent[Out any](ctx context.Context, c *Client, id, signature string, in any) (Out, error) {
	var out Out
	s, ok := c.runtime.catalog.scenes[id]
	if !ok {
		return out, ErrSceneNotFound
	}
	current, err := s.config.Definition.Signature()
	if err != nil {
		return out, err
	}
	if current != signature {
		return out, fmt.Errorf("%s: Agent 契约已变更，请重新生成 Go 绑定", id)
	}
	input, text := in.(string)
	if !text {
		raw, err := json.Marshal(in)
		if err != nil {
			return out, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
		}
		input = string(raw)
	}
	result, err := c.runtime.Run(ctx, id, c.actor, nil, input)
	if err != nil {
		return out, err
	}
	if textOut, ok := any(&out).(*string); ok {
		*textOut = result.Output.Text
		return out, nil
	}
	if err := json.Unmarshal(result.Output.JSON, &out); err != nil {
		return out, fmt.Errorf("%w: %w", ErrInvalidOutput, err)
	}
	return out, nil
}
