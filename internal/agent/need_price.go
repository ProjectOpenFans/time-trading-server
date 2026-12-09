package agent

var needHourlyYuan = [...]int64{
	100, 110, 110, 120, 120, 130, 140, 140, 150, 160, 170, 170,
	180, 190, 200, 210, 220, 230, 250, 260, 270, 280, 300, 310,
	330, 350, 360, 380, 400, 420, 440, 460, 490, 500, 550, 550,
	600, 600, 650, 700, 700, 750, 800, 850, 850, 900, 950, 1000,
	1050, 1100, 1150, 1250, 1300, 1350, 1400, 1500, 1550, 1650, 1750, 1800,
	1900, 2000, 2100, 2200, 2300, 2450, 2550, 2700, 2800, 2950, 3100, 3250,
	3400, 3600,
}

func (o NeedValuationOutput) HourlyRateCents() *int64 {
	s := o.Scores
	if s == nil {
		return nil
	}
	switch s.City {
	case 0, -2, -3, -7, -11:
	default:
		return nil
	}
	points := int(s.Skills + s.City)
	for _, scale := range []struct {
		level  int64
		points []int
	}{
		{s.Level - 1, []int{-17, -8, 0, 8, 17}},
		{s.Proof, []int{-3, 0}},
		{s.Scarcity, []int{-2, 0, 2, 4}},
		{s.Stakes, []int{-5, 0, 6, 8}},
		{s.Brand, []int{-2, 0, 2, 5, 6}},
		{s.Reach, []int{0, 2, 5, 8}},
		{s.Charm, []int{-2, 0, 4, 8}},
	} {
		if scale.level < 0 || scale.level >= int64(len(scale.points)) {
			return nil
		}
		points += scale.points[scale.level]
	}
	index := max(0, min(len(needHourlyYuan)-1, points+28))
	return new(100 * needHourlyYuan[index])
}
