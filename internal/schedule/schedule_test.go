package schedule

import (
	"testing"
	"time"
)

func TestDue(t *testing.T) {
	loc := time.FixedZone("test", -7*60*60)
	now := time.Date(2026, 7, 22, 10, 30, 0, 0, loc) // Wednesday
	ptr := func(v time.Time) *time.Time { return &v }
	tests := []struct {
		name, spec, window string
		last               *time.Time
		want               bool
	}{
		{"never run", "daily", "", nil, true},
		{"daily before midnight", "daily", "", ptr(time.Date(2026, 7, 21, 23, 59, 0, 0, loc)), true},
		{"daily today", "daily", "", ptr(time.Date(2026, 7, 22, 0, 0, 0, 0, loc)), false},
		{"weekly occurrence newer", "weekly:monday", "", ptr(time.Date(2026, 7, 19, 12, 0, 0, 0, loc)), true},
		{"weekly already ran", "weekly:monday", "", ptr(time.Date(2026, 7, 20, 0, 0, 0, 0, loc)), false},
		{"every elapsed", "every:2h", "", ptr(now.Add(-2 * time.Hour)), true},
		{"every not elapsed", "every:2h", "", ptr(now.Add(-time.Hour)), false},
		{"window start inclusive", "daily", "10:30-11:00", nil, true},
		{"window end exclusive", "daily", "09:00-10:30", nil, false},
		{"never outside window", "daily", "11:00-12:00", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := Parse(tt.spec)
			if err != nil {
				t.Fatal(err)
			}
			w, err := ParseWindow(tt.window)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := Due(s, w, now, tt.last)
			if got != tt.want {
				t.Fatalf("Due()=%v, want %v", got, tt.want)
			}
		})
	}
}

func TestParseRejectsInvalid(t *testing.T) {
	for _, value := range []string{"", "weekly:Monday", "weekly:funday", "every:0s", "every:nope"} {
		if _, err := Parse(value); err == nil {
			t.Errorf("Parse(%q) succeeded", value)
		}
	}
	for _, value := range []string{"9:00-10:00", "10:00-10:00", "12:00-11:00", "24:00-25:00"} {
		if _, err := ParseWindow(value); err == nil {
			t.Errorf("ParseWindow(%q) succeeded", value)
		}
	}
}
