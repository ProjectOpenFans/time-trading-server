package profile

import (
	"cmp"
	"hash/fnv"
	"slices"
	"strconv"
	"time"
)

var beijing = time.FixedZone("北京时间", 8*60*60)

func rotationPoints(id int64, day string) int64 {
	h := fnv.New32a()
	h.Write([]byte(strconv.FormatInt(id, 10) + "|" + day))
	return int64(h.Sum32()%5) - 2
}

func (s listedSeller) points(now time.Time, viewerID int64, viewerCity string, rotation int64) int64 {
	total := s.Look + s.Clear + rotation
	switch {
	case s.Week.Minutes >= 600:
		total += 10
	case s.Week.Minutes >= 180:
		total += 8
	case s.Week.Minutes > 0:
		total += 4
	}
	if s.Week.Minutes > 0 && !s.Week.Earliest.IsZero() && !s.Week.Earliest.After(now.Add(48*time.Hour)) {
		total += 2
	}
	if !s.HasAvatar {
		total -= 5
	}
	switch {
	case s.TagCount == 0:
		total -= 10
	case s.TagCount <= 2:
		total -= 4
	}
	age := now.Sub(time.UnixMicro(s.FirstListedAt))
	if age >= 0 && age <= 7*24*time.Hour {
		total += 5
	}
	if s.GuideCents > 0 && s.GuideCents < s.HourlyRateCents {
		premium := s.HourlyRateCents - s.GuideCents
		switch {
		case premium-s.GuideCents > s.GuideCents/2:
			total -= 10
		case premium > s.GuideCents/2:
			total -= 5
		}
	}
	if viewerID != 0 && viewerID != s.UserID {
		total += s.Fit
		if viewerCity != "" && viewerCity == s.City {
			total += 8
		}
	}
	return max(0, min(100, total))
}

func naturalOrder(a, b listedSeller) int {
	return cmp.Or(cmp.Compare(b.Total, a.Total), cmp.Compare(b.Week.Minutes, a.Week.Minutes),
		cmp.Compare(b.FirstListedAt, a.FirstListedAt), cmp.Compare(a.UserID, b.UserID))
}

func diversify(ordered []listedSeller, personalized bool) []listedSeller {
	lanes := make(map[string][]int)
	var sunk []listedSeller
	for i, s := range ordered {
		if s.Week.Minutes == 0 {
			sunk = append(sunk, s)
			continue
		}
		lanes[s.Lane] = append(lanes[s.Lane], i)
	}
	out := make([]listedSeller, 0, len(ordered))
	seen := make(map[string]bool)
	last, run := "", 0
	for len(lanes) > 0 {
		missing := 0
		for lane := range lanes {
			if lane != "其他" && !seen[lane] {
				missing++
			}
		}
		needLane := missing > 0 && (!personalized || len(out) < 10 && missing >= 10-len(out))
		best := len(ordered)
		for lane, positions := range lanes {
			if needLane && (lane == "其他" || seen[lane]) {
				continue
			}
			if run >= 2 && last == lane && len(lanes) > 1 {
				continue
			}
			best = min(best, positions[0])
		}
		s := ordered[best]
		out = append(out, s)
		seen[s.Lane] = true
		if last == s.Lane {
			run++
		} else {
			last, run = s.Lane, 1
		}
		lanes[s.Lane] = lanes[s.Lane][1:]
		if len(lanes[s.Lane]) == 0 {
			delete(lanes, s.Lane)
		}
	}
	return append(out, sunk...)
}

func (order ListSort) primary(s listedSeller) int64 {
	switch order {
	case SortAvailableToday:
		if s.Week.AvailableToday {
			return 1
		}
	case SortNewlyListed:
		return s.FirstListedAt
	case SortMostMinutes:
		return s.Week.Minutes
	case SortHourlyRateAsc:
		return -s.HourlyRateCents
	case SortHourlyRateDesc:
		return s.HourlyRateCents
	}
	return 0
}

func (q ListCriteria) rankedIDs(sellers []listedSeller, now time.Time, viewerID int64, city string, rotate bool) ([]int64, []int64) {
	day := now.In(beijing).Format("2006-1-2")
	var matches []listedSeller
	var needFit []int64
	for _, s := range sellers {
		if !q.matches(s) {
			continue
		}
		var jitter int64
		if rotate {
			jitter = rotationPoints(s.UserID, day)
		}
		s.Total = s.points(now, viewerID, city, jitter)
		matches = append(matches, s)
		if viewerID != 0 && s.UserID != viewerID && !s.FitCurrent {
			needFit = append(needFit, s.UserID)
		}
	}
	slices.SortFunc(matches, naturalOrder)
	ordered := diversify(matches, viewerID != 0)
	if q.Sort != SortDefault {
		slices.SortStableFunc(ordered, func(a, b listedSeller) int { return cmp.Compare(q.Sort.primary(b), q.Sort.primary(a)) })
	}
	ids := make([]int64, len(ordered))
	for i, s := range ordered {
		ids[i] = s.UserID
	}
	return ids, needFit
}
