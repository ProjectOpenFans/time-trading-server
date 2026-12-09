package calendar

import (
	"strings"
	"time"
)

func BeijingDateReference(at time.Time) string {
	today := beijingMidnight(at, 0)
	weekdays := []string{"一", "二", "三", "四", "五", "六", "日"}
	index := (int(today.Weekday()) + 6) % 7
	monday := today.AddDate(0, 0, -index)
	parts := []string{"今天 " + today.Format(time.DateOnly) + " 周" + weekdays[index], "明天 " + today.AddDate(0, 0, 1).Format(time.DateOnly), "后天 " + today.AddDate(0, 0, 2).Format(time.DateOnly)}
	for i, week := range []string{"本周", "下周"} {
		dates := make([]string, 7)
		for day, name := range weekdays {
			dates[day] = "周" + name + " " + monday.AddDate(0, 0, i*7+day).Format(time.DateOnly)
		}
		parts = append(parts, week+" "+strings.Join(dates, "，"))
	}
	return strings.Join(parts, "。")
}
