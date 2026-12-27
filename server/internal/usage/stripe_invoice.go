package usage

import "time"

// validStripePeriod preserves UTC-day billing for midnight anchors. Other
// anchors require an exact monthly period, including end-of-month clamping.
func validStripePeriod(anchor, start, end time.Time) bool {
	anchor, start, end = anchor.UTC(), start.UTC(), end.UTC()
	if start.IsZero() || start.Before(anchor) || !end.After(start) {
		return false
	}
	if isUTCMidnight(anchor) {
		return isUTCMidnight(start) && isUTCMidnight(end)
	}
	monthIndex := func(t time.Time) int { return t.Year()*12 + int(t.Month()) }
	if monthIndex(end)-monthIndex(start) != 1 {
		return false
	}
	boundary := func(t time.Time) bool {
		day := min(anchor.Day(), time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day())
		expected := time.Date(t.Year(), t.Month(), day, anchor.Hour(), anchor.Minute(), anchor.Second(), anchor.Nanosecond(), time.UTC)
		return t.Equal(expected)
	}
	return boundary(start) && boundary(end)
}

func isUTCMidnight(value time.Time) bool {
	value = value.UTC()
	return value.Hour() == 0 && value.Minute() == 0 && value.Second() == 0 && value.Nanosecond() == 0
}
