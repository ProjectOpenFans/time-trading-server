package agent

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"time-trading-server/internal/buyrequest"
)

func TestPricingToolDocumentsBasisAndReturnsBusinessFeedback(t *testing.T) {
	reg := NewRegistry(nil, nil)
	tool := reg.tools["preview_buy_pricing"]
	var schema Schema
	if err := json.Unmarshal(tool.Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{buyrequest.Duration, buyrequest.Rate, buyrequest.Total, "basis"} {
		p := schema.Properties[name]
		if p.Title == "" || p.Description == "" {
			t.Fatalf("%s missing parameter guidance", name)
		}
	}
	basis := schema.Properties["basis"].Items
	if basis == nil || !slices.Equal(basis.Enum, []string{buyrequest.Duration, buyrequest.Rate, buyrequest.Total}) {
		t.Fatal("basis options", basis)
	}
	ctx := WithBuyerEditor(t.Context(), buyrequest.Editor{})
	for _, args := range []string{`{"basis":["unknown"]}`, `{"basis":["duration_minutes","duration_minutes"]}`} {
		raw, err := tool.Run(ctx, Actor{}, args)
		var issue struct{ Issue, Field string }
		if err != nil || json.Unmarshal(raw, &issue) != nil || issue.Issue != "invalid_pricing" || issue.Field != "pricing" {
			t.Fatalf("%s returned %s, %v", args, raw, err)
		}
	}
	if _, err := tool.Run(ctx, Actor{}, `{"basis":[42]}`); !errors.Is(err, ErrInvalidToolArgs) {
		t.Fatal("non-string basis", err)
	}
}
