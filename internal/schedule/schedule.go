package schedule

import (
	"fmt"
	"strings"
	"time"
)

type Kind int

const (
	Daily Kind = iota
	Weekly
	Every
)

type Schedule struct {
	Kind     Kind
	Weekday  time.Weekday
	Interval time.Duration
}

type Window struct {
	StartMinute int
	EndMinute   int
}

type Retry struct {
	Limit, Count int
	After        time.Duration
	Failed       bool
}

func Parse(value string) (Schedule, error) {
	if value == "daily" {
		return Schedule{Kind: Daily}, nil
	}
	if strings.HasPrefix(value, "every:") {
		d, err := time.ParseDuration(strings.TrimPrefix(value, "every:"))
		if err != nil || d <= 0 {
			return Schedule{}, fmt.Errorf("invalid schedule %q", value)
		}
		return Schedule{Kind: Every, Interval: d}, nil
	}
	if strings.HasPrefix(value, "weekly:") {
		name := strings.TrimPrefix(value, "weekly:")
		for day := time.Sunday; day <= time.Saturday; day++ {
			if strings.ToLower(day.String()) == name {
				return Schedule{Kind: Weekly, Weekday: day}, nil
			}
		}
	}
	return Schedule{}, fmt.Errorf("invalid schedule %q", value)
}

func ParseWindow(value string) (*Window, error) {
	if value == "" {
		return nil, nil
	}
	parts := strings.Split(value, "-")
	if len(parts) != 2 {
		return nil, fmt.Errorf("invalid window %q", value)
	}
	start, err := clockMinute(parts[0])
	if err != nil {
		return nil, fmt.Errorf("invalid window %q", value)
	}
	end, err := clockMinute(parts[1])
	if err != nil || start >= end {
		return nil, fmt.Errorf("invalid window %q", value)
	}
	return &Window{StartMinute: start, EndMinute: end}, nil
}

func clockMinute(value string) (int, error) {
	if len(value) != 5 || value[2] != ':' {
		return 0, fmt.Errorf("bad time")
	}
	t, err := time.Parse("15:04", value)
	if err != nil {
		return 0, err
	}
	return t.Hour()*60 + t.Minute(), nil
}

// NextPeriod returns the regular period boundary following a run, before any
// window restriction. Calendar schedules use the supplied time's location.
func (s Schedule) NextPeriod(lastRun time.Time) time.Time {
	switch s.Kind {
	case Daily:
		return startOfLocalDate(lastRun, 1)
	case Weekly:
		daysAhead := (int(s.Weekday) - int(lastRun.Weekday()) + 7) % 7
		if daysAhead == 0 {
			daysAhead = 7
		}
		return startOfLocalDate(lastRun, daysAhead)
	default:
		return lastRun.Add(s.Interval)
	}
}

// startOfLocalDate finds the first instant of the target date after lastRun.
// A clock change can skip or repeat midnight, or skip the entire date.
func startOfLocalDate(lastRun time.Time, daysAhead int) time.Time {
	year, month, day := lastRun.Date()
	wallMidnight := time.Date(year, month, day+daysAhead, 0, 0, 0, 0, time.UTC)
	for t := lastRun; ; {
		_, offset := t.Zone()
		candidate := wallMidnight.Add(-time.Duration(offset) * time.Second).In(t.Location())
		if !candidate.After(t) {
			return t
		}
		_, zoneEnd := t.ZoneBounds()
		if !zoneEnd.IsZero() && zoneEnd.After(t) && !zoneEnd.After(candidate) {
			t = zoneEnd
			continue
		}
		_, candidateOffset := candidate.Zone()
		if candidateOffset == offset {
			return candidate
		}
		// ZoneBounds can return stale extrapolated bounds near year end.
		t = nextMinute(t)
	}
}

// NextDue returns the earliest permitted time at or after now, and whether
// it is a retry. A retry must fit before the next regular period begins.
func NextDue(s Schedule, window *Window, now time.Time, lastRun *time.Time, retry Retry) (time.Time, bool) {
	if lastRun == nil {
		return clampToWindow(now, window), false
	}
	last := lastRun.In(now.Location())
	regular := s.NextPeriod(last)
	if retry.Failed && retry.Count < retry.Limit && now.Before(regular) {
		candidate := clampToWindow(atOrAfter(last.Add(retry.After), now), window)
		if candidate.Before(regular) {
			return candidate, true
		}
	}
	return clampToWindow(atOrAfter(regular, now), window), false
}

func atOrAfter(candidate, now time.Time) time.Time {
	if candidate.Before(now) {
		return now
	}
	return candidate
}

// clampToWindow moves t forward to the nearest instant inside the window.
func clampToWindow(t time.Time, window *Window) time.Time {
	for !window.contains(t) {
		minute := t.Hour()*60 + t.Minute()
		untilStart := (window.StartMinute - minute + 24*60) % (24 * 60)
		step := nextMinute(t)
		start := step.Add(time.Duration(untilStart-1) * time.Minute)
		// Recalculate at a clock change so a skipped or repeated hour
		// cannot move a retry outside its local-time window.
		_, zoneEnd := t.ZoneBounds()
		if !zoneEnd.IsZero() && zoneEnd.After(t) && !zoneEnd.After(start) {
			t = zoneEnd
		} else if window.contains(start) {
			return start
		} else {
			t = step
		}
	}
	return t
}

func nextMinute(t time.Time) time.Time {
	return t.Add(time.Minute - time.Duration(t.Second())*time.Second - time.Duration(t.Nanosecond()))
}

func (w *Window) contains(t time.Time) bool {
	minute := t.Hour()*60 + t.Minute()
	return w == nil || (minute >= w.StartMinute && minute < w.EndMinute)
}

func Due(s Schedule, window *Window, now time.Time, lastRun *time.Time, retry Retry) (bool, string) {
	if !window.contains(now) {
		return false, "outside window"
	}
	next, _ := NextDue(s, window, now, lastRun, retry)
	if next.After(now) {
		return false, "not due"
	}
	return true, "due"
}
