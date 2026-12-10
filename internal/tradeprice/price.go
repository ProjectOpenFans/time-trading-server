package tradeprice

import "math/big"

const (
	MinMinutes            int64 = 5
	MaxContractTotalCents int64 = 100_000_000
)

func ValidRate(rate int64) bool { return rate >= 100 && rate%100 == 0 }

func ratio(a, b, add, divisor int64, wholeYuan bool) int64 {
	var n big.Int
	n.Mul(big.NewInt(a), big.NewInt(b))
	n.Add(&n, big.NewInt(add))
	n.Quo(&n, big.NewInt(divisor))
	if wholeYuan {
		yuan := big.NewInt(100)
		n.Quo(&n, yuan)
		n.Mul(&n, yuan)
	}
	if !n.IsInt64() {
		return 0
	}
	return n.Int64()
}

func Total(minutes, rate int64) int64 {
	if minutes < MinMinutes || !ValidRate(rate) {
		return 0
	}
	return ratio(minutes, rate, 30, 60, false)
}

func Rate(minutes, budget int64) int64 {
	if minutes < MinMinutes || budget <= 0 {
		return 0
	}
	return ratio(budget, 60, 0, minutes, true)
}

func Minutes(rate, budget int64) int64 {
	if !ValidRate(rate) || budget <= 0 {
		return 0
	}
	minutes := ratio(budget, 60, 0, rate, false)
	if minutes < MinMinutes {
		return 0
	}
	return minutes
}

func AdjustHourlyRate(base int64, percent, delta *int64) (int64, bool) {
	if (percent == nil) == (delta == nil) || !ValidRate(base) {
		return 0, false
	}
	var change big.Int
	if percent != nil {
		change.Mul(big.NewInt(base/100), big.NewInt(*percent))
	} else {
		change.SetInt64(*delta)
	}
	change.Add(&change, big.NewInt(base))
	change.Add(&change, big.NewInt(500))
	step := big.NewInt(1000)
	change.Quo(&change, step)
	change.Mul(&change, step)
	if change.Sign() <= 0 || !change.IsInt64() {
		return 0, false
	}
	return change.Int64(), true
}
