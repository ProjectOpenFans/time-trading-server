package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/sqlite"
)

func TestBrokerToolReadsOnlyCurrentBuyersPublishedMaterials(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "broker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, `INSERT INTO users (email,password_hash,created_at,updated_at)
		VALUES ('buyer','hash',0,0),('other','hash',0,0)`)
	if err != nil {
		t.Fatal(err)
	}
	requests := buyrequest.NewService(db, calendar.NewService(db))
	reg := NewRegistry(nil, time.Now)
	reg.BindBuyRequests(requests)
	tool := reg.tools[publishedBuyRequest]
	if !tool.RequiresUser {
		t.Fatal("material lookup requires a buyer")
	}
	owner := buyrequest.Owner{UserID: 1}
	start := time.Now().UTC().Truncate(time.Minute).Add(24 * time.Hour)
	r, _, err := requests.Create(ctx, owner, buyrequest.Patch{
		Title: buyrequest.Set("聊设计"), Details: buyrequest.Set("讨论设计决策"), PrivateNotes: buyrequest.Set("倾向上午"), MeetingMode: buyrequest.Set("online"),
		ExpectedTotalPriceCents: buyrequest.Set(new(int64(25000))),
		TimeWindows:             buyrequest.Set([]calendar.Slot{{StartAt: start, EndAt: start.Add(3 * time.Hour)}}),
	})
	if err != nil {
		t.Fatal(err)
	}
	args := fmt.Sprintf(`{"id":%d}`, r.ID)
	lookup := func(userID int64) *buyrequest.BuyRequest {
		t.Helper()
		data, err := tool.Run(ctx, Actor{UserID: userID}, args)
		var material struct {
			Request *buyrequest.BuyRequest `json:"buy_request"`
		}
		if err != nil || json.Unmarshal(data, &material) != nil {
			t.Fatal(string(data), err)
		}
		return material.Request
	}
	if _, err := tool.Run(ctx, Actor{}, args); !errors.Is(err, ErrAuthenticationRequired) {
		t.Fatal(err)
	}
	if _, err := tool.Run(ctx, Actor{UserID: 2}, `{"id":1,"buyer_id":1}`); !errors.Is(err, ErrInvalidToolArgs) {
		t.Fatal(err)
	}
	if lookup(1) != nil {
		t.Fatal("draft visible to broker")
	}
	if _, err := requests.Publish(ctx, owner, r.ID); err != nil {
		t.Fatal(err)
	}
	model := &scriptedModel{replies: []llm.Result{
		reply(llm.FinishToolCalls, nil, toolCall("material", publishedBuyRequest, args)),
		reply(llm.FinishStop, "已读取"),
	}}
	runtime := testRuntime(t, reg, model, "读取买家的委托材料", map[string]any{"tools": []string{publishedBuyRequest}})
	var material struct {
		Request buyrequest.BuyRequest `json:"buy_request"`
	}
	_, err = runtime.RunObserved(ctx, supportID, Actor{UserID: 1}, nil, "查看这份委托", func(o Observation) {
		if o.Event.Name == publishedBuyRequest {
			if err := json.Unmarshal(o.Result, &material); err != nil {
				t.Fatal(err)
			}
		}
	})
	if err != nil || material.Request.ID != r.ID || material.Request.PrivateNotes != "倾向上午" ||
		material.Request.ExpectedTotalPriceCents == nil || *material.Request.ExpectedTotalPriceCents != 25000 || material.Request.DurationMinutes != nil {
		t.Fatal(material, err)
	}
	if lookup(2) != nil {
		t.Fatal("another buyer's material was returned")
	}
	if err := requests.Delete(ctx, owner, r.ID); !errors.Is(err, buyrequest.ErrPublished) {
		t.Fatal(err)
	}
	if lookup(1) == nil {
		t.Fatal("published material disappeared after refused deletion")
	}
}
