package scheduler

import (
	"testing"
	"time"
)

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestScheduleNextDaily(t *testing.T) {
	loc := mustLoc(t, "Asia/Shanghai")
	s, err := ParseSchedule("0 6 * * *", loc)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 29, 5, 59, 59, 0, loc)
	got := s.Next(at)
	want := time.Date(2026, 12, 29, 6, 0, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("Next(%v) = %v, want %v", at, got, want)
	}

	at = time.Date(2026, 12, 29, 6, 0, 0, 0, loc)
	got = s.Next(at)
	want = time.Date(2026, 12, 30, 6, 0, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("Next(%v) = %v, want %v", at, got, want)
	}
}

func TestScheduleNextRangesAndWeekdays(t *testing.T) {
	loc := mustLoc(t, "Asia/Shanghai")
	s, err := ParseSchedule("*/15 9-17 * * 1-5", loc)
	if err != nil {
		t.Fatal(err)
	}
	// Friday 17:50 -> Monday 09:00.
	at := time.Date(2026, 12, 25, 17, 50, 0, 0, loc)
	got := s.Next(at)
	want := time.Date(2026, 12, 28, 9, 0, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("Next(%v) = %v, want %v", at, got, want)
	}

	// Friday 09:07 -> Friday 09:15.
	at = time.Date(2026, 12, 25, 9, 7, 0, 0, loc)
	got = s.Next(at)
	want = time.Date(2026, 12, 25, 9, 15, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("Next(%v) = %v, want %v", at, got, want)
	}
}

func TestScheduleDayOfMonthOrWeekday(t *testing.T) {
	loc := mustLoc(t, "UTC")
	s, err := ParseSchedule("0 0 1 * 1", loc)
	if err != nil {
		t.Fatal(err)
	}
	// 2026-01-01 is Thursday and matches day-of-month 1.
	at := time.Date(2025, 12, 31, 12, 0, 0, 0, loc)
	want := time.Date(2026, 1, 1, 0, 0, 0, 0, loc)
	if got := s.Next(at); !got.Equal(want) {
		t.Fatalf("Next(%v) = %v, want %v", at, got, want)
	}
	// 2026-01-05 is Monday and matches day-of-week 1.
	at = time.Date(2026, 1, 4, 12, 0, 0, 0, loc)
	want = time.Date(2026, 1, 5, 0, 0, 0, 0, loc)
	if got := s.Next(at); !got.Equal(want) {
		t.Fatalf("Next(%v) = %v, want %v", at, got, want)
	}
}

func TestScheduleSundaySeven(t *testing.T) {
	loc := mustLoc(t, "UTC")
	s, err := ParseSchedule("30 8 * * 7", loc)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 28, 12, 0, 0, 0, loc) // Monday
	want := time.Date(2027, 1, 3, 8, 30, 0, 0, loc) // Sunday
	if got := s.Next(at); !got.Equal(want) {
		t.Fatalf("Next(%v) = %v, want %v", at, got, want)
	}
}

func TestParseScheduleRejectsBadExpressions(t *testing.T) {
	for _, expr := range []string{
		"",
		"0 6 * *",
		"60 6 * * *",
		"0 24 * * *",
		"0 6 0 * *",
		"0 6 * 13 *",
		"0 6 * * 8",
		"0 6 * * */0",
		"0 6 * * 1-5-7",
		"a 6 * * *",
	} {
		if _, err := ParseSchedule(expr, time.UTC); err == nil {
			t.Errorf("ParseSchedule(%q) succeeded, want error", expr)
		}
	}
}
