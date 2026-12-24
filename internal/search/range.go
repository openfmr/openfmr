package search

import (
	"errors"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Range is a stretch of time, including both ends.
// A zero Low means it has no beginning, and a zero High that it has no end.
type Range struct{ Low, High time.Time }

// PostgreSQL stores times to the microsecond.
const tick = time.Microsecond

var (
	errDate   = errors.New("must be a date such as 2026, 2026-03, 2026-03-15 or 2026-03-15T10:00:00Z")
	errNumber = errors.New("must be a number")
)

// ParseTime reads a FHIR date or time as the whole period it could mean:
// 2026-03 is all of March. A value without a time zone is in zone.
func ParseTime(s string, zone *time.Location) (Range, error) {
	date, clock, hasClock := strings.Cut(s, "T")
	if !hasClock {
		for _, l := range []struct {
			layout              string
			years, months, days int
		}{{"2006", 1, 0, 0}, {"2006-01", 0, 1, 0}, {"2006-01-02", 0, 0, 1}} {
			if t, err := time.ParseInLocation(l.layout, date, zone); err == nil && t.Year() > 0 {
				return Range{t.UTC(), t.AddDate(l.years, l.months, l.days).Add(-tick).UTC()}, nil
			}
		}
		return Range{}, errDate
	}
	if strings.Contains(clock, ",") {
		return Range{}, errDate
	}
	length := time.Second
	if _, fraction, ok := strings.Cut(clock, "."); ok {
		digits := strings.IndexFunc(fraction, func(r rune) bool { return r < '0' || r > '9' })
		if digits < 0 {
			digits = len(fraction)
		}
		for range min(digits, 6) {
			length /= 10
		}
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02T15:04Z07:00", "2006-01-02T15:04"} {
		if t, err := time.ParseInLocation(layout, s, zone); err == nil && t.Year() > 0 {
			if strings.HasPrefix(layout, "2006-01-02T15:04Z") || layout == "2006-01-02T15:04" {
				length = time.Minute
			}
			t = t.Truncate(tick).UTC()
			return Range{t, t.Add(length - tick)}, nil
		}
	}
	return Range{}, errDate
}

// Number is an exact decimal number: digits × 10^exponent.
type Number struct {
	digits   *big.Int
	exponent int
}

var numberPattern = regexp.MustCompile(`^([+-]?[0-9]+)(?:\.([0-9]+))?(?:[eE]([+-]?[0-9]{1,3}))?$`)

// ParseNumber reads a decimal number, keeping how precisely it was written.
func ParseNumber(s string) (Number, error) {
	m := numberPattern.FindStringSubmatch(s)
	if m == nil || len(s) > 64 {
		return Number{}, errNumber
	}
	digits, ok := new(big.Int).SetString(m[1]+m[2], 10)
	exponent := 0
	if m[3] != "" {
		var err error
		if exponent, err = strconv.Atoi(m[3]); err != nil {
			return Number{}, errNumber
		}
	}
	if !ok || exponent > 100 || exponent < -100 {
		return Number{}, errNumber
	}
	return Number{digits, exponent - len(m[2])}, nil
}

// String writes the number in a form PostgreSQL reads exactly.
func (n Number) String() string { return n.digits.String() + "e" + strconv.Itoa(n.exponent) }

// Float returns the nearest float64.
func (n Number) Float() float64 {
	f, _ := strconv.ParseFloat(n.String(), 64)
	return f
}

func (n Number) rat() *big.Rat {
	r, _ := new(big.Rat).SetString(n.String())
	return r
}

// around returns n ± offset/10 of its last digit, or n ± 10% when offset is 0.
func (n Number) around(offset int64) (low, high Number) {
	ten := new(big.Int).Mul(n.digits, big.NewInt(10))
	delta := big.NewInt(offset)
	if offset == 0 {
		delta = new(big.Int).Abs(n.digits)
	}
	return Number{new(big.Int).Sub(ten, delta), n.exponent - 1}, Number{new(big.Int).Add(ten, delta), n.exponent - 1}
}

// Below and Above round a number outwards to a float64, so that a
// comparison with the rounded number never misses a match.
func Below(f float64) float64 { return math.Nextafter(f, math.Inf(-1)) }

// Above is the opposite of [Below].
func Above(f float64) float64 { return math.Nextafter(f, math.Inf(1)) }
