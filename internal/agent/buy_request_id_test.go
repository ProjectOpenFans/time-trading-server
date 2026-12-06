package agent

import (
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"testing"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/sqlite"
)

func TestPublishedBuyRequestIntegerIDs(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "requests.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.ExecContext(ctx, `INSERT INTO users (id,email,password_hash,created_at,updated_at) VALUES (1,'buyer','hash',0,0);
		INSERT INTO buy_requests (id,buyer_id,title,details,meeting_mode,expected_total_price_cents,created_at,updated_at) VALUES
        (1,1,'第一份委托','咨询','online',500,0,0),(9007199254740993,1,'作品集点评','咨询','online',500,0,0),(9223372036854775807,1,'设计咨询','咨询','online',500,0,0);
        INSERT INTO buy_request_time_windows SELECT id,60,3600 FROM buy_requests;
        INSERT INTO buy_request_publications(buy_request_id,published_at,matching_deadline_at,updated_at) SELECT id,0,3600,0 FROM buy_requests`)
	if err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry(nil, nil)
	registry.BindBuyRequests(buyrequest.NewService(db, calendar.NewService(db)))
	tool := registry.tools[publishedBuyRequest]
	for raw, want := range map[string]int64{
		"1": 1, "1.0": 1, "1e0": 1, "0.1e1": 1,
		"9007199254740993.0": 9007199254740993, "9.223372036854775807e18": math.MaxInt64,
	} {
		data, err := tool.Run(ctx, Actor{UserID: 1}, `{"id":`+raw+`}`)
		var result struct {
			Request buyrequest.BuyRequest `json:"buy_request"`
		}
		if err != nil || json.Unmarshal(data, &result) != nil || result.Request.ID != want {
			t.Errorf("ID %s: want %d, got %s, %v", raw, want, data, err)
		}
	}
	for _, raw := range []string{"0", "-1", "1.0000000000000000001", "9223372036854775808", `"1"`, "null"} {
		if _, err := tool.Run(ctx, Actor{UserID: 1}, `{"id":`+raw+`}`); !errors.Is(err, ErrInvalidToolArgs) {
			t.Errorf("ID %s: got %v, want invalid arguments", raw, err)
		}
	}
}
