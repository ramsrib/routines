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

// NextDue returns the earliest instant at or after now when the job could
// fire: the schedule's next period boundary after lastRun, clamped into the
// window. Mirrors Due: NextDue(now) == now exactly when Due(now) is true.
func NextDue(s Schedule, window *Window, now time.Time, lastRun *time.Time) time.Time {
	candidate := now
	if lastRun != nil {
		switch s.Kind {
		case Daily:
			midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
			if !lastRun.Before(midnight) {
				candidate = midnight.AddDate(0, 0, 1)
			}
		case Weekly:
			daysBack := (int(now.Weekday()) - int(s.Weekday) + 7) % 7
			occurrence := time.Date(now.Year(), now.Month(), now.Day()-daysBack, 0, 0, 0, 0, now.Location())
			if !occurrence.After(*lastRun) {
				occurrence = occurrence.AddDate(0, 0, 7)
			}
			if occurrence.After(now) {
				candidate = occurrence
			}
		case Every:
			if next := lastRun.Add(s.Interval); next.After(now) {
				candidate = next
			}
		}
	}
	return clampToWindow(candidate, window)
}

// clampToWindow moves t forward to the nearest instant inside the window:
// t itself when already inside, today's window start when before it, and
// tomorrow's window start when past today's end.
func clampToWindow(t time.Time, window *Window) time.Time {
	if window == nil {
		return t
	}
	minute := t.Hour()*60 + t.Minute()
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
	switch {
	case minute < window.StartMinute:
		return day.Add(time.Duration(window.StartMinute) * time.Minute)
	case minute >= window.EndMinute:
		return day.AddDate(0, 0, 1).Add(time.Duration(window.StartMinute) * time.Minute)
	default:
		return t
	}
}

func Due(s Schedule, window *Window, now time.Time, lastRun *time.Time) (bool, string) {
	if window != nil {
		minute := now.Hour()*60 + now.Minute()
		if minute < window.StartMinute || minute >= window.EndMinute {
			return false, "outside window"
		}
	}
	if lastRun == nil {
		return true, "due"
	}
	var due bool
	switch s.Kind {
	case Daily:
		midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		due = lastRun.Before(midnight)
	case Weekly:
		daysBack := (int(now.Weekday()) - int(s.Weekday) + 7) % 7
		occurrence := time.Date(now.Year(), now.Month(), now.Day()-daysBack, 0, 0, 0, 0, now.Location())
		due = occurrence.After(*lastRun) && !occurrence.After(now)
	case Every:
		due = now.Sub(*lastRun) >= s.Interval
	}
	if !due {
		return false, "not due"
	}
	return true, "due"
}
