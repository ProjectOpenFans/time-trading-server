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
