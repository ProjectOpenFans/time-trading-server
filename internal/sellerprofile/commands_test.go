package sellerprofile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/files"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/sqlite"
	"time-trading-server/internal/testfixture"
)

func commandTestDB(t *testing.T) (*Commands, calendar.Slot) {
	t.Helper()
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "commands.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for id := int64(1); id <= 2; id++ {
		_, err = db.ExecContext(ctx, `INSERT INTO users(id,email,password_hash,created_at,updated_at) VALUES(?,?,'hash',0,0)`, id, fmt.Sprintf("owner%d@example.test", id))
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.ExecContext(ctx, `INSERT INTO profiles(user_id,handle,nickname,city,gender,created_at,updated_at) VALUES(?,?,?,'上海','male',0,0)`, id, fmt.Sprintf("TEST%d", id), fmt.Sprintf("小李%d", id))
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []struct {
		owner       int64
		purpose, id string
	}{{1, files.Avatar, "face"}, {1, files.Portfolio, "pic-a"}, {1, files.Portfolio, "pic-b"}, {1, files.Portfolio, "pic-c"}, {2, files.Portfolio, "theirs"}} {
		if err := testfixture.ReadyFile(ctx, db, f.owner, f.purpose, f.id); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().In(beijing)
	start := time.Date(now.Year(), now.Month(), now.Day()+2, 10, 0, 0, 0, beijing)
	slot := calendar.Slot{StartAt: start.UTC(), EndAt: start.Add(time.Hour).UTC()}
	_, err = profile.NewService(db).CreateListing(ctx, 1, profile.ListingInput{ListingFields: profile.ListingFields{Tags: []string{"摄影师"}, Bio: "拍街景", ExpectedHourlyRateCents: new(int64(100000))},
		TradingPreferences: []string{"低于500别叫我"}, AttachmentFileIDs: []string{"pic-a", "pic-b"}, Availabilities: []calendar.AvailabilityInput{{Slot: slot}}})
	if err != nil {
		t.Fatal(err)
	}
	return NewCommands(db, nil), slot
}

func commandOutput(t *testing.T, s *Commands, raw string) {
	t.Helper()
	var output agent.ProfileFixOutput
	if err := json.Unmarshal([]byte(raw), &output); err != nil {
		t.Fatal(err)
	}
	s.parse = func(context.Context, int64, agent.ProfileFixInput) (agent.ProfileFixOutput, error) {
		return output, nil
	}
}
func runCommand(t *testing.T, s *Commands, id, text string, ids ...string) CommandResult {
	t.Helper()
	r, err := s.Run(t.Context(), 1, CommandInput{id, text, ids})
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func commandValues(t *testing.T, s *Commands) Values {
	t.Helper()
	v, _, err := s.snapshot(t.Context(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestProfileCommandEditsAllFieldsAndRestoresOnlyItsChanges(t *testing.T) {
	s, _ := commandTestDB(t)
	commandOutput(t, s, `{"handoff":false,"nickname":"阿诚","city":"北京","gender":"female","bio":"教你拍街景","avatar_file_id":"face","photo_ids":["pic-b","pic-c","pic-a"],"add_tags":["带过10人的产品团队"],"remove_preferences":["低于500别叫我"],"add_preferences":["低于800别叫我"],"rate_percent":20}`)
	r := runCommand(t, s, "all", "改个人资料", "face", "pic-c")
	v := commandValues(t, s)
	if r.Status != "applied" || len(r.ChangedFields) != 9 || r.UndoID != "all" || v.City != "北京" || v.Nickname != "阿诚" || v.Gender != "female" || v.Bio != "教你拍街景" || avatarID(v.ProfileFields) != "face" || !slices.Equal(v.AttachmentFileIDs, []string{"pic-b", "pic-c", "pic-a"}) || v.ExpectedHourlyRateCents != 120000 || !slices.Equal(v.TradingPreferences, []string{"低于800别叫我"}) || !slices.Contains(v.Tags, "带过10人的产品团队") {
		t.Fatal(r, v)
	}
	var count int
	if err := s.db.QueryRow("SELECT count(*) FROM discovery_jobs WHERE kind='valuation' AND seller_id=1").Scan(&count); err != nil || count != 2 {
		t.Fatal("one valuation for the committed identity and tags", count, err)
	}
	undo, err := s.Undo(t.Context(), 1, UndoInput{"all"})
	v = commandValues(t, s)
	if err != nil || undo.Status != "undone" || v.Nickname != "小李1" || v.City != "上海" || v.Bio != "拍街景" || v.Gender != "male" || v.AvatarFileID != nil || v.ExpectedHourlyRateCents != 100000 || !slices.Equal(v.AttachmentFileIDs, []string{"pic-a", "pic-b"}) || !slices.Equal(v.Tags, []string{"摄影师"}) || !slices.Equal(v.TradingPreferences, []string{"低于500别叫我"}) {
		t.Fatal(undo, err, v)
	}
	if again, err := s.Undo(t.Context(), 1, UndoInput{"all"}); err != nil || again.Status != "undone" {
		t.Fatal(again, err)
	}
	if replay := runCommand(t, s, "all", "改个人资料", "face", "pic-c"); replay.Status != "undone" {
		t.Fatal(replay)
	}

	commandOutput(t, s, `{"handoff":false,"photo_ids":["pic-b","pic-a"]}`)
	runCommand(t, s, "reorder", "对调照片")
	identity := v.Identity
	identity.Nickname = "我后来手动改的"
	if _, err := profile.NewService(s.db).Update(t.Context(), 1, identity); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Undo(t.Context(), 1, UndoInput{"reorder"}); err != nil {
		t.Fatal(err)
	}
	v = commandValues(t, s)
	if v.Nickname != identity.Nickname || v.AttachmentFileIDs[0] != "pic-a" {
		t.Fatal(v)
	}
}

func TestProfileCommandGuardsOwnershipAtomicityAndSupersededUndo(t *testing.T) {
	s, _ := commandTestDB(t)
	ctx := t.Context()
	commandOutput(t, s, `{"handoff":false,"city":"杭州","avatar_file_id":"face"}`)
	if r := runCommand(t, s, "unselected", "换头像和城市"); r.Status != "reminder" || !r.Handoff || commandValues(t, s).City != "上海" {
		t.Fatal(r)
	}
	if _, err := s.Run(ctx, 1, CommandInput{"foreign", "用它", []string{"theirs"}}); !errors.Is(err, files.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := s.Run(ctx, 2, CommandInput{"unlisted", "改价", nil}); !errors.Is(err, profile.ErrListingRequired) {
		t.Fatal(err)
	}
	commandOutput(t, s, `{"handoff":false,"city":"杭州","bio":"这段简介超过十八个字因此整个修改需要退回原句"}`)
	if r := runCommand(t, s, "long-bio", "改城市和简介"); r.Status != "reminder" || commandValues(t, s).City != "上海" {
		t.Fatal(r)
	}
	commandOutput(t, s, `{"handoff":false,"add_tags":["低于800别叫我"],"hourly_rate_cents":90000}`)
	if r := runCommand(t, s, "private", "改价和标签"); r.Status != "reminder" || commandValues(t, s).ExpectedHourlyRateCents != 100000 {
		t.Fatal(r)
	}
	commandOutput(t, s, `{"handoff":false,"city":"杭州","remove_tags":["找不到"]}`)
	if r := runCommand(t, s, "not-found", "删标签和改城市"); r.Status != "reminder" || commandValues(t, s).City != "上海" {
		t.Fatal(r)
	}
	commandOutput(t, s, `{"handoff":true,"hourly_rate_cents":150000}`)
	r := runCommand(t, s, "price", "时价改为1500，这个价会不会太高")
	if r.Status != "applied" || !r.Handoff {
		t.Fatal(r)
	}
	if _, err := s.Undo(ctx, 2, UndoInput{"price"}); !errors.Is(err, ErrUndoUnavailable) {
		t.Fatal(err)
	}
	commandOutput(t, s, `{"handoff":false,"city":"杭州"}`)
	runCommand(t, s, "city", "搬到杭州")
	if _, err := s.Undo(ctx, 1, UndoInput{"price"}); !errors.Is(err, ErrUndoUnavailable) {
		t.Fatal(err)
	}
	v := commandValues(t, s)
	v.City = "深圳"
	if _, err := profile.NewService(s.db).Update(ctx, 1, v.Identity); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Undo(ctx, 1, UndoInput{"city"}); !errors.Is(err, ErrUndoConflict) || commandValues(t, s).City != "深圳" {
		t.Fatal(err)
	}
}

func TestProfileCommandConcurrentRetryAppliesRelativePriceOnce(t *testing.T) {
	s, _ := commandTestDB(t)
	entered := sync.WaitGroup{}
	entered.Add(2)
	s.parse = func(context.Context, int64, agent.ProfileFixInput) (agent.ProfileFixOutput, error) {
		entered.Done()
		entered.Wait()
		return agent.ProfileFixOutput{RatePercent: new(int64(20))}, nil
	}
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			r, err := s.Run(t.Context(), 1, CommandInput{"retry", "涨两成", nil})
			if err == nil && r.UndoID != "retry" {
				err = fmt.Errorf("receipt %+v", r)
			}
			errs <- err
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if commandValues(t, s).ExpectedHourlyRateCents != 120000 {
		t.Fatal("relative price applied twice")
	}
	if _, err := s.Run(t.Context(), 1, CommandInput{"retry", "再涨一成", nil}); !errors.Is(err, ErrCommandID) {
		t.Fatal(err)
	}
}

func TestProfileCommandProtectsOccupiedTimeAndNewReservationOnUndo(t *testing.T) {
	s, slot := commandTestDB(t)
	ctx := t.Context()
	date := slot.StartAt.In(beijing).Format(time.DateOnly)
	bookings := booking.NewService(s.db, calendar.NewService(s.db))
	hold := func(id int64) {
		t.Helper()
		b, err := bookings.Sign(ctx, 2, id, 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		b, err = bookings.Sign(ctx, 1, id, b.Version, 1)
		if err != nil || b.Status != booking.AwaitingPayment {
			t.Fatal(b.Status, err)
		}
	}
	id, err := testfixture.Booking(ctx, s.db, 2, 1, nil, slot.StartAt, slot.EndAt, time.Now(), "预约")
	if err != nil {
		t.Fatal(err)
	}
	hold(id)
	var state string
	err = s.db.QueryRowContext(ctx, "SELECT state FROM bookings WHERE id=?", id).Scan(&state)
	if err != nil || state != "awaiting_payment" {
		t.Fatal(state, err)
	}
	commandOutput(t, s, fmt.Sprintf(`{"handoff":false,"nickname":"不应保存","hourly_rate_cents":9900,"times":[{"source":"关掉那段时间","date":"%s","weekly":false,"open":false,"start_minute":600,"end_minute":660}]}`, date))
	r := runCommand(t, s, "locked", "改名改价，关掉那段时间")
	v := commandValues(t, s)
	if r.Status != "reminder" || !strings.Contains(r.Receipt, "占用") || v.Nickname != "小李1" || v.ExpectedHourlyRateCents != 100000 || len(v.DateOverrides) != 0 {
		t.Fatal(r, v)
	}
	var revision int64
	if err := s.db.QueryRowContext(ctx, "SELECT revision FROM bookings WHERE id=?", id).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if _, err := bookings.ConfirmPayment(ctx, 2, id, revision); err != nil {
		t.Fatal(err)
	}
	if r := runCommand(t, s, "paid-lock", "改名改价，关掉那段时间"); r.Status != "reminder" || !strings.Contains(r.Receipt, "占用") {
		t.Fatal(r)
	}
	later := slot.StartAt.AddDate(0, 0, 2)
	date = later.In(beijing).Format(time.DateOnly)
	commandOutput(t, s, fmt.Sprintf(`{"handoff":false,"hourly_rate_cents":90000,"times":[{"source":"开一小时","date":"%s","weekly":false,"open":true,"start_minute":600,"end_minute":660}]}`, date))
	if r := runCommand(t, s, "open", "开一小时，改时价"); r.Status != "applied" {
		t.Fatal(r)
	}
	id, err = testfixture.Booking(ctx, s.db, 2, 1, nil, later, later.Add(time.Hour), time.Now(), "新预约")
	if err != nil {
		t.Fatal(err)
	}
	hold(id)
	if _, err := s.Undo(ctx, 1, UndoInput{"open"}); !errors.Is(err, ErrUndoConflict) || commandValues(t, s).ExpectedHourlyRateCents != 90000 {
		t.Fatal(err)
	}
}

func TestProfileCommandAmbiguousWeekdayOpensOnlyOnce(t *testing.T) {
	s, _ := commandTestDB(t)
	commandOutput(t, s, `{"handoff":false,"times":[{"source":"周四下午也有空","weekly":true,"weekday":4,"open":true,"start_minute":720,"end_minute":1080}]}`)
	r := runCommand(t, s, "weekday", "周四下午也有空")
	v := commandValues(t, s)
	if r.Status != "applied" || !strings.Contains(r.Receipt, "仅这一次") || len(v.DateOverrides) == 0 || len(v.Availabilities) != 1 {
		t.Fatal(r, v.Rules)
	}
	if _, err := s.Undo(t.Context(), 1, UndoInput{"weekday"}); err != nil || len(commandValues(t, s).DateOverrides) != 0 {
		t.Fatal(err)
	}
}

func TestProfileCommandUsesBeijingWeekAndIgnoresWrongModelDate(t *testing.T) {
	now := time.Date(2026, 12, 9, 18, 0, 0, 0, time.UTC)
	for _, c := range []struct{ source, want string }{{"周四下午也有空", "2026-12-10"}, {"本周六有空", "2026-12-12"}, {"下周四下午有空", "2026-12-17"}} {
		day, date := spokenDay(c.source, now, false, nil, new("2027-01-01"))
		slot, err := commandSlot(now, day, date, 720, 1080, false)
		if err != nil || slot.StartAt.In(beijing).Format(time.DateOnly) != c.want {
			t.Fatal(c, slot, err)
		}
	}
}

func TestProfileCommandCannotOverwriteAnEditMadeDuringParsing(t *testing.T) {
	s, _ := commandTestDB(t)
	s.parse = func(ctx context.Context, _ int64, _ agent.ProfileFixInput) (agent.ProfileFixOutput, error) {
		_, err := profile.NewService(s.db).UpdateListing(ctx, 1, profile.ListingPatch{ExpectedHourlyRateCents: new(int64(80000))})
		return agent.ProfileFixOutput{RatePercent: new(int64(20))}, err
	}
	r := runCommand(t, s, "while-parsing", "涨两成")
	if r.Status != "reminder" || commandValues(t, s).ExpectedHourlyRateCents != 80000 {
		t.Fatal(r)
	}
}

func TestProfileCommandRejectsTenPhotosTogetherWithOtherChanges(t *testing.T) {
	s, _ := commandTestDB(t)
	var ids []string
	for i := range 10 {
		id := fmt.Sprintf("new-photo-%d", i)
		if err := testfixture.ReadyFile(t.Context(), s.db, 1, files.Portfolio, id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	out, err := json.Marshal(agent.ProfileFixOutput{PhotoIds: &ids, Nickname: new("新昵称")})
	if err != nil {
		t.Fatal(err)
	}
	commandOutput(t, s, string(out))
	r := runCommand(t, s, "many-photos", "换十张照片并改昵称", ids...)
	if r.Status != "reminder" || !strings.Contains(r.Receipt, "9张") || commandValues(t, s).Nickname != "小李1" {
		t.Fatal(r)
	}
}
