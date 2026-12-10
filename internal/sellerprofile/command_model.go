package sellerprofile

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/files"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/tradeprice"
)

var beijing = time.FixedZone("北京时间", 8*60*60)

type commandFile = struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Purpose string `json:"purpose"`
}
type commandPeriod = struct {
	EndAt   string `json:"end_at"`
	Kind    string `json:"kind"`
	StartAt string `json:"start_at"`
}

func modelInput(text string, v Values, selected []files.Selected, now time.Time) agent.ProfileFixInput {
	in := agent.ProfileFixInput{Text: text, BeijingDates: calendar.BeijingDateReference(now) + "。当前 " + now.In(beijing).Format("15:04")}
	p := &in.Profile
	p.Nickname, p.City, p.Gender, p.AvatarFileID, p.Bio = v.Nickname, v.City, v.Gender, avatarID(v.ProfileFields), v.Bio
	p.HourlyRateCents, p.Tags, p.Preferences = v.ExpectedHourlyRateCents, v.Tags, v.TradingPreferences
	p.Photos = []commandFile{}
	for _, f := range v.Attachments {
		p.Photos = append(p.Photos, commandFile{f.FileID, f.Name, files.Portfolio})
	}
	if len(selected) > 0 {
		items := make([]commandFile, 0, len(selected))
		for _, f := range selected {
			items = append(items, commandFile{f.FileID, f.Name, f.Purpose})
		}
		in.SelectedFiles = &items
	}
	p.Schedule = []commandPeriod{}
	add := func(kind string, slot calendar.Slot) {
		p.Schedule = append(p.Schedule, commandPeriod{slot.EndAt.In(beijing).Format(time.RFC3339), kind, slot.StartAt.In(beijing).Format(time.RFC3339)})
	}
	for _, a := range v.Availabilities {
		kind := a.Repeat
		if kind == "" {
			if !a.EndAt.After(now) {
				continue
			}
			kind = "once"
		}
		add(kind, a.Slot)
	}
	for _, d := range v.DateOverrides {
		if d.EndAt.After(now) {
			add(string(d.State), d.Slot)
		}
	}
	return in
}

func listChange(current []string, add, remove *[]string, field string) ([]string, error) {
	var delta TagChanges
	if add != nil {
		delta.Add = *add
	}
	if remove != nil {
		for _, v := range *remove {
			if !slices.Contains(current, v) {
				return nil, commandProblem("当前资料里没有要删除的" + field + "。")
			}
		}
		delta.Remove = *remove
	}
	if field == "标签" && (add != nil || remove != nil) {
		return delta.edit(current)
	}
	return delta.apply(current), nil
}

var (
	recurring    = regexp.MustCompile(`(?i)每(个|逢)?(周|星期|礼拜|工作日|天)|每逢|以后|今后|从今|平时|一般|固定|长期|常规|逢(周|星期|礼拜)|(周[一二三四五六日天末]|星期[一二三四五六日天]|工作日)[^，。；]{0,8}(都|均)|weekly|every`)
	onceOnly     = regexp.MustCompile(`这(一?次|周|星期|礼拜)|本周|下(一?个)?(周|星期|礼拜|工作日)|临时|仅这|只这|今天|明天|后天`)
	namedWeekday = regexp.MustCompile(`(周|星期|礼拜)([一二三四五六日天])`)
	datedTime    = regexp.MustCompile(`[年月号]|[0-9]日|[0-9][-/.][0-9]|今天|明早|明晚|明天|后天|下下|周后|周前|周以|周之|星期后|星期前|隔周|过后的`)
)

func spokenDay(source string, now time.Time, weekly bool, weekday *int64, date *string) (*int64, *string) {
	matches := namedWeekday.FindAllStringSubmatch(source, 2)
	if len(matches) != 1 || datedTime.MatchString(source) {
		return weekday, date
	}
	day := int64(7)
	for i, name := range []string{"一", "二", "三", "四", "五", "六"} {
		if matches[0][2] == name {
			day = int64(i + 1)
			break
		}
	}
	if !weekly && onceOnly.MatchString(source) {
		offset := 0
		switch {
		case strings.Contains(source, "下周") || strings.Contains(source, "下星期") || strings.Contains(source, "下礼拜"):
			offset = 7
		case strings.Contains(source, "这周") || strings.Contains(source, "本周") || strings.Contains(source, "这星期") || strings.Contains(source, "这礼拜"):
		default:
			return weekday, date
		}
		t := now.In(beijing)
		monday := t.AddDate(0, 0, -(int(t.Weekday())+6)%7)
		return nil, new(monday.AddDate(0, 0, offset+int(day)-1).Format(time.DateOnly))
	}
	return &day, nil
}

func commandSlot(now time.Time, weekday *int64, date *string, start, end int64, weekly bool) (calendar.Slot, error) {
	if (date == nil) == (weekday == nil) || start < 0 || start >= end || end > 1440 || end-start < 5 {
		return calendar.Slot{}, calendar.ErrInvalidRequest
	}
	t := now.In(beijing)
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, beijing)
	if date != nil {
		if weekly {
			return calendar.Slot{}, calendar.ErrInvalidRequest
		}
		var err error
		day, err = time.ParseInLocation(time.DateOnly, *date, beijing)
		if err != nil {
			return calendar.Slot{}, calendar.ErrInvalidRequest
		}
	} else {
		if *weekday < 1 || *weekday > 7 {
			return calendar.Slot{}, calendar.ErrInvalidRequest
		}
		day = day.AddDate(0, 0, (int(*weekday)%7-int(day.Weekday())+7)%7)
		endAt := day.Add(time.Duration(end) * time.Minute)
		if !endAt.After(t) || !weekly && endAt.Sub(calendar.CeilToMinute(t)) < 5*time.Minute {
			day = day.AddDate(0, 0, 7)
		}
	}
	slot := calendar.Slot{StartAt: day.Add(time.Duration(start) * time.Minute).UTC(), EndAt: day.Add(time.Duration(end) * time.Minute).UTC()}
	if !weekly && slot.StartAt.Before(now) {
		slot.StartAt = calendar.CeilToMinute(now)
	}
	if !slot.EndAt.After(slot.StartAt) {
		return calendar.Slot{}, commandProblem("这个时段已过去。")
	}
	return slot, nil
}

func describeTime(s calendar.Slot, weekly, open bool) string {
	start, end := s.StartAt.In(beijing), s.EndAt.In(beijing)
	day := start.Format("1月2日")
	if weekly {
		day = "每周" + []string{"日", "一", "二", "三", "四", "五", "六"}[start.Weekday()]
	}
	last := end.Format("15:04")
	if end.Day() != start.Day() && last == "00:00" {
		last = "24:00"
	}
	action := "关闭"
	if open {
		action = "开放"
	}
	description := fmt.Sprintf("%s%s %s–%s", action, day, start.Format("15:04"), last)
	if !weekly {
		description += "（仅这一次）"
	}
	return description
}

func planCommand(text string, current Values, selected []files.Selected, out agent.ProfileFixOutput, now time.Time) (Values, []string, error) {
	if out.Blocked != nil {
		return Values{}, nil, commandProblem(*out.Blocked)
	}
	patch := ProfileChanges{Nickname: out.Nickname, City: out.City, Gender: out.Gender, Bio: out.Bio, AvatarFileID: out.AvatarFileID, AttachmentFileIDs: out.PhotoIds, ExpectedHourlyRateCents: out.HourlyRateCents}
	allowed := func(id, purpose string) bool {
		return slices.ContainsFunc(selected, func(f files.Selected) bool { return f.FileID == id && f.Purpose == purpose })
	}
	if id := patch.AvatarFileID; id != nil && *id != "" && *id != avatarID(current.ProfileFields) && !allowed(*id, files.Avatar) {
		return Values{}, nil, commandProblem("请先选中要设为头像的图片。")
	}
	if patch.Bio != nil && *patch.Bio != current.Bio && utf8.RuneCountInString(strings.TrimSpace(*patch.Bio)) > 18 {
		return Values{}, nil, commandProblem("一句话简介最多18字。")
	}
	if out.PhotoIds != nil {
		photos := make(map[string]bool, len(current.Attachments)+len(selected))
		for _, f := range current.Attachments {
			photos[f.FileID] = strings.HasPrefix(f.ContentType, "image/")
		}
		for _, f := range selected {
			if f.Purpose == files.Portfolio {
				photos[f.FileID] = strings.HasPrefix(f.ContentType, "image/")
			}
		}
		count := 0
		for _, id := range *out.PhotoIds {
			image, ok := photos[id]
			if !ok {
				return Values{}, nil, commandProblem("请先选中要使用的照片。")
			}
			if image {
				count++
			}
		}
		if count > 9 && slices.ContainsFunc(*out.PhotoIds, func(id string) bool { return photos[id] && !slices.Contains(current.AttachmentFileIDs, id) }) {
			return Values{}, nil, commandProblem("个人页最多展示9张照片。")
		}
	}
	if out.RateDeltaCents != nil || out.RatePercent != nil {
		if out.HourlyRateCents != nil || out.RateDeltaCents != nil && out.RatePercent != nil {
			return Values{}, nil, commandProblem("请明确要设置的时价或一个调价幅度。")
		}
		rate, ok := tradeprice.AdjustHourlyRate(current.ExpectedHourlyRateCents, out.RatePercent, out.RateDeltaCents)
		if !ok {
			return Values{}, nil, profile.ErrListingRate
		}
		patch.ExpectedHourlyRateCents = &rate
	}
	next := current
	next.ProfileFields = patch.apply(current.ProfileFields)
	var err error
	next.Tags, err = listChange(current.Tags, out.AddTags, out.RemoveTags, "标签")
	if err != nil {
		return Values{}, nil, err
	}
	next.TradingPreferences, err = listChange(current.TradingPreferences, out.AddPreferences, out.RemovePreferences, "交易倾向")
	if err != nil {
		return Values{}, nil, err
	}
	if out.Times == nil {
		return next, nil, nil
	}
	next.Availabilities = slices.Clone(current.Availabilities)
	var details []string
	for _, item := range *out.Times {
		if strings.TrimSpace(item.Source) == "" || !strings.Contains(text, item.Source) {
			return Values{}, nil, commandProblem("没有找到这段排班对应的原话。")
		}
		weekly := item.Weekly && recurring.MatchString(item.Source) && !onceOnly.MatchString(item.Source)
		weekday, date := spokenDay(item.Source, now, weekly, item.Weekday, item.Date)
		slot, err := commandSlot(now, weekday, date, item.StartMinute, item.EndMinute, weekly)
		if err != nil {
			return Values{}, nil, err
		}
		changed, err := next.Rules.SetOpening(slot, weekly, item.Open)
		if err != nil {
			return Values{}, nil, err
		}
		if !changed && !item.Open {
			return Values{}, nil, commandProblem("当前没有这段可关闭的时间。")
		}
		if changed {
			details = append(details, describeTime(slot, weekly, item.Open))
		}
	}
	return next, details, nil
}
