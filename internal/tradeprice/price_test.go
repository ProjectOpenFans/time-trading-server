package tradeprice

import (
	"math"
	"testing"
)

func TestRoundTripAndBounds(t *testing.T) {
	for _, c := range []struct{ min, rate, budget, total int64 }{
		{25, 10000, 4167, 4167}, {45, 13300, 10000, 9975}, {5, 100, 9, 8}, {23, 26100, 10005, 10005}, {6, 10000, 1000, 1000},
	} {
		if r := Rate(c.min, c.budget); r != c.rate || Total(c.min, r) != c.total || Minutes(r, c.budget) != c.min {
			t.Fatal(c, r, Total(c.min, r), Minutes(r, c.budget))
		}
	}
	if Rate(6, 922337203685477581) != 9223372036854775800 {
		t.Fatal("representable whole-yuan rate near int64 maximum")
	}
	if Total(4, 10000) != 0 || Total(5, 99) != 0 || Total(5, 199) != 0 || Rate(45, 74) != 0 || Minutes(10000, 4166) != 24 || Minutes(100, 8) != 0 || Minutes(90000, 50000) != 33 || Total(math.MaxInt64, 10000) != 0 {
		t.Fatal("invalid or unrepresentable price")
	}
}
