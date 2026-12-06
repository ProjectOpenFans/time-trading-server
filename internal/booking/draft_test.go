package booking

import (
	"encoding/json"
	"errors"
	"testing"

	"time-trading-server/internal/contract"
)

func TestPrivateChangesValidateMergedTermsWithoutChangingBase(t *testing.T) {
	f := newBookingFixture(t)
	base := VersionInput{Slot: f.slot, Title: "交流", Details: "讨论合同", HourlyRateCents: 6000, MeetingMode: "offline", Location: new("西门"), Attachments: []contract.Attachment{{Name: "时间表", URL: "https://example.test/list", SizeBytes: new(int64(7))}}}
	for _, raw := range []string{`{"meeting_mode":"online"}`, `{"title":null}`, `{"title":false}`, `{"location":12}`, `{"hourly_rate_cents":"3"}`, `{"attachments":null}`, `{"attachments":[{"name":"坏链接","url":"javascript:alert(1)","size_bytes":0}]}`, `{"attachments":[{"name":"文件","url":"https://example.test/a","size_bytes":1,"extra":0}]}`, `{"total_price_cents":123}`, `{"buyer_id":4}`, `{"start_at":"not-a-time"}`} {
		var changes DraftChanges
		if err := json.Unmarshal([]byte(raw), &changes); err != nil {
			t.Fatal(err)
		}
		if _, err := base.WithChanges(changes); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("accepted %s: %v", raw, err)
		}
	}
	for _, raw := range []string{`{"location":"另一门","attachments":[]}`, `{"meeting_mode":"online","location":null}`} {
		var changes DraftChanges
		if err := json.Unmarshal([]byte(raw), &changes); err != nil {
			t.Fatal(err)
		}
		updated, err := base.WithChanges(changes)
		if err != nil || updated.TotalPriceCents <= 0 || *base.Location != "西门" || len(base.Attachments) != 1 || base.Attachments[0].Name != "时间表" {
			t.Fatal(updated, base, err)
		}
	}
}
