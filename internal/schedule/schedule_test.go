package schedule

import (
	"archive/zip"
	"io/fs"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestCalendarBoundaryAtSkippedMidnight(t *testing.T) {
	loc, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	last := time.Date(2026, time.September, 5, 23, 0, 0, 0, loc)
	want := time.Date(2026, time.September, 6, 1, 0, 0, 0, loc)
	for _, spec := range []string{"daily", "weekly:sunday"} {
		t.Run(spec, func(t *testing.T) {
			s, err := Parse(spec)
			if err != nil {
				t.Fatal(err)
			}
			now := last.Add(15 * time.Minute)
			if due, _ := Due(s, nil, now, &last, Retry{}); due {
				t.Errorf("due again on the same local date at %v", now)
			}
			if next, _ := NextDue(s, nil, now, &last, Retry{}); !next.Equal(want) {
				t.Errorf("NextDue()=%v, want %v", next, want)
			}
			if due, _ := Due(s, nil, want, &last, Retry{}); !due {
				t.Errorf("not due at the start of the next period, %v", want)
			}
		})
	}
}

func TestNextPeriodAcrossDateChanges(t *testing.T) {
	for _, tt := range []struct {
		name, zone, spec, last, want string
	}{
		{"first of two midnights", "America/Havana", "daily", "2026-10-31T23:00:00-04:00", "2026-11-01T00:00:00-04:00"},
		{"whole date skipped", "Pacific/Apia", "weekly:friday", "2011-12-29T23:00:00-10:00", "2011-12-31T00:00:00+14:00"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			loc, err := time.LoadLocation(tt.zone)
			if err != nil {
				t.Fatal(err)
			}
			last, err := time.Parse(time.RFC3339, tt.last)
			if err != nil {
				t.Fatal(err)
			}
			want, err := time.Parse(time.RFC3339, tt.want)
			if err != nil {
				t.Fatal(err)
			}
			s, err := Parse(tt.spec)
			if err != nil {
				t.Fatal(err)
			}
			if got := s.NextPeriod(last.In(loc)); !got.Equal(want) {
				t.Fatalf("NextPeriod()=%v, want %v", got, want)
			}
		})
	}
}

func TestWindowAfterLastZoneBoundOfLeapYear(t *testing.T) {
	// Use Go's bundled data to exercise the extrapolated POSIX rules even
	// where the system database publishes an explicit transition for 2040.
	zones, err := zip.OpenReader(filepath.Join(runtime.GOROOT(), "lib", "time", "zoneinfo.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer zones.Close()
	name := "America/Los_Angeles"
	data, err := fs.ReadFile(&zones.Reader, name)
	if err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocationFromTZData(name, data)
	if err != nil {
		t.Fatal(err)
	}
	window, err := ParseWindow("07:00-09:00")
	if err != nil {
		t.Fatal(err)
	}
	last := time.Date(2040, time.December, 30, 8, 0, 0, 0, loc)
	now := last.Add(15 * time.Minute)
	want := time.Date(2040, time.December, 31, 7, 0, 0, 0, loc)
	next, _ := NextDue(Schedule{Kind: Daily}, window, now, &last, Retry{})
	if !next.Equal(want) {
		t.Fatalf("NextDue()=%v, want %v", next, want)
	}
	if due, _ := Due(Schedule{Kind: Daily}, window, now, &last, Retry{}); due {
		t.Fatal("job became due twice on the same day")
	}
}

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
			got, _ := Due(s, w, now, tt.last, Retry{})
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

func TestNextDue(t *testing.T) {
	loc := time.FixedZone("test", -7*60*60)
	now := time.Date(2026, 7, 22, 10, 30, 0, 0, loc) // Wednesday, 10:30
	ptr := func(v time.Time) *time.Time { return &v }
	at := func(day, hour, min int) time.Time {
		return time.Date(2026, 7, day, hour, min, 0, 0, loc)
	}
	tests := []struct {
		name, spec, window string
		last               *time.Time
		want               time.Time
	}{
		{"never run no window", "daily", "", nil, now},
		{"never run before window", "daily", "12:00-14:00", nil, at(22, 12, 0)},
		{"daily ran yesterday", "daily", "", ptr(at(21, 9, 0)), now},
		{"daily ran today", "daily", "", ptr(at(22, 6, 0)), at(23, 0, 0)},
		{"daily ran today with window", "daily", "05:00-12:00", ptr(at(22, 6, 0)), at(23, 5, 0)},
		{"daily due but window closed", "daily", "05:00-09:00", ptr(at(21, 6, 0)), at(23, 5, 0)},
		{"every not elapsed", "every:2h", "", ptr(at(22, 9, 0)), at(22, 11, 0)},
		{"every elapsed", "every:2h", "", ptr(at(22, 8, 0)), now},
		{"weekly ran this occurrence", "weekly:monday", "", ptr(at(20, 8, 0)), at(27, 0, 0)},
		{"weekly missed occurrence", "weekly:monday", "", ptr(at(13, 8, 0)), now},
		{"weekly future with window", "weekly:monday", "06:00-10:00", ptr(at(20, 8, 0)), at(27, 6, 0)},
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
			got, _ := NextDue(s, w, now, tt.last, Retry{})
			if !got.Equal(tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
			// Consistency with Due: next == now exactly when due now.
			due, _ := Due(s, w, now, tt.last, Retry{})
			if due != got.Equal(now) || got.Before(now) {
				t.Fatalf("NextDue/Due disagree: due=%v next=%v", due, got)
			}
		})
	}
}

func TestRetryDue(t *testing.T) {
	loc := time.FixedZone("test", -7*60*60)
	at := func(day, hour, min int) time.Time {
		return time.Date(2026, 7, day, hour, min, 0, 0, loc)
	}
	monday := at(20, 7, 0)
	tuesday := at(21, 7, 0)
	wednesday := at(22, 7, 0)
	tests := []struct {
		name, spec, window string
		last, now, next    time.Time
		count, limit       int
		delay              time.Duration
		failed, retry      bool
	}{
		{"daily waiting", "daily", "", wednesday, at(22, 7, 59), at(22, 8, 0), 0, 1, time.Hour, true, true},
		{"daily delay elapsed", "daily", "", wednesday, at(22, 8, 0), at(22, 8, 0), 0, 1, time.Hour, true, true},
		{"daily no retries configured", "daily", "", wednesday, at(22, 8, 0), at(23, 0, 0), 0, 0, time.Hour, true, false},
		{"daily success", "daily", "", wednesday, at(22, 8, 0), at(23, 0, 0), 0, 1, time.Hour, false, false},
		{"daily exhausted", "daily", "", wednesday, at(22, 8, 0), at(23, 0, 0), 1, 1, time.Hour, true, false},
		{"daily window start", "daily", "08:00-10:00", wednesday, at(22, 7, 30), at(22, 8, 0), 0, 1, 30 * time.Minute, true, true},
		{"daily window end", "daily", "06:00-08:00", wednesday, at(22, 8, 0), at(23, 6, 0), 0, 1, time.Hour, true, false},
		{"daily new period", "daily", "", wednesday, at(23, 0, 0), at(23, 0, 0), 1, 1, 24 * time.Hour, true, false},
		{"weekly waiting", "weekly:monday", "", monday, at(20, 7, 59), at(20, 8, 0), 0, 2, time.Hour, true, true},
		{"weekly second retry", "weekly:monday", "", monday, at(20, 8, 1), at(20, 8, 1), 1, 2, time.Hour, true, true},
		{"weekly exhausted", "weekly:monday", "", monday, wednesday, at(27, 0, 0), 2, 2, time.Hour, true, false},
		{"weekly retry next window", "weekly:monday", "06:00-08:00", monday, at(20, 8, 0), at(21, 6, 0), 0, 1, time.Hour, true, true},
		{"weekly retry at window start", "weekly:monday", "06:00-08:00", monday, at(21, 6, 0), at(21, 6, 0), 0, 1, time.Hour, true, true},
		{"weekly window waits past boundary", "weekly:monday", "06:00-08:00", at(26, 7, 0), at(26, 8, 0), at(27, 6, 0), 0, 1, time.Hour, true, false},
		{"weekly new period", "weekly:monday", "", tuesday, at(27, 0, 0), at(27, 0, 0), 2, 2, time.Hour, true, false},
		{"every retry first", "every:2h", "", wednesday, at(22, 7, 59), at(22, 8, 0), 0, 1, time.Hour, true, true},
		{"every due retry", "every:2h", "", wednesday, at(22, 8, 0), at(22, 8, 0), 0, 1, time.Hour, true, true},
		{"every interval first", "every:30m", "", wednesday, at(22, 7, 15), at(22, 7, 30), 0, 1, time.Hour, true, false},
		{"every interval wins tie", "every:1h", "", wednesday, at(22, 8, 0), at(22, 8, 0), 0, 1, time.Hour, true, false},
		{"every exhausted", "every:2h", "", wednesday, at(22, 8, 0), at(22, 9, 0), 1, 1, time.Hour, true, false},
		{"every new period after exhaustion", "every:2h", "", wednesday, at(22, 9, 0), at(22, 9, 0), 1, 1, time.Hour, true, false},
		{"every window waits past boundary", "every:2h", "06:00-08:00", wednesday, at(22, 8, 0), at(23, 6, 0), 0, 1, time.Hour, true, false},
		{"every retries in next window before boundary", "every:24h", "06:00-08:00", wednesday, at(22, 8, 0), at(23, 6, 0), 0, 1, time.Hour, true, true},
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
			policy := Retry{Limit: tt.limit, Count: tt.count, After: tt.delay, Failed: tt.failed}
			next, retry := NextDue(s, w, tt.now, &tt.last, policy)
			if !next.Equal(tt.next) || retry != tt.retry {
				t.Fatalf("NextDue()=(%v, %v), want (%v, %v)", next, retry, tt.next, tt.retry)
			}
			due, reason := Due(s, w, tt.now, &tt.last, policy)
			if due != tt.next.Equal(tt.now) {
				t.Fatalf("Due()=%v (%s), want %v", due, reason, tt.next.Equal(tt.now))
			}
		})
	}
}

func TestRetryWindowAcrossClockChange(t *testing.T) {
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, window, last, next string
	}{
		{"skipped window start", "02:30-04:00", "2026-03-08T01:30:00-08:00", "2026-03-08T03:00:00-07:00"},
		{"repeated window start", "01:00-01:15", "2026-11-01T01:20:00-07:00", "2026-11-01T01:00:00-08:00"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			last, err := time.Parse(time.RFC3339, tt.last)
			if err != nil {
				t.Fatal(err)
			}
			want, err := time.Parse(time.RFC3339, tt.next)
			if err != nil {
				t.Fatal(err)
			}
			w, err := ParseWindow(tt.window)
			if err != nil {
				t.Fatal(err)
			}
			s := Schedule{Kind: Daily}
			policy := Retry{Limit: 1, After: 15 * time.Minute, Failed: true}
			next, retry := NextDue(s, w, last.In(loc), &last, policy)
			if !next.Equal(want) || !retry || !w.contains(next) {
				t.Fatalf("NextDue()=(%v, %v), want (%v, true) inside the window", next, retry, want)
			}
		})
	}
}
