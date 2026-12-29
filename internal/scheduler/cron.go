package scheduler

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is a parsed five-field cron expression (minute hour day-of-month
// month day-of-week) bound to a location. It supports *, lists, ranges and
// step values, with 0 and 7 both meaning Sunday.
type Schedule struct {
	minute uint64
	hour   uint64
	dom    uint64
	month  uint64
	dow    uint64
	domAny bool
	dowAny bool
	loc    *time.Location
}

func ParseSchedule(expr string, loc *time.Location) (*Schedule, error) {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron %q: expected 5 fields", expr)
	}
	if loc == nil {
		loc = time.Local
	}
	minute, _, err := parseField(fields[0], 0, 59, nil)
	if err != nil {
		return nil, fmt.Errorf("cron %q minute: %w", expr, err)
	}
	hour, _, err := parseField(fields[1], 0, 23, nil)
	if err != nil {
		return nil, fmt.Errorf("cron %q hour: %w", expr, err)
	}
	dom, domAny, err := parseField(fields[2], 1, 31, nil)
	if err != nil {
		return nil, fmt.Errorf("cron %q day-of-month: %w", expr, err)
	}
	month, _, err := parseField(fields[3], 1, 12, monthNames)
	if err != nil {
		return nil, fmt.Errorf("cron %q month: %w", expr, err)
	}
	dow, dowAny, err := parseField(fields[4], 0, 7, dayNames)
	if err != nil {
		return nil, fmt.Errorf("cron %q day-of-week: %w", expr, err)
	}
	// Normalize Sunday 7 to 0.
	if dow&(1<<7) != 0 {
		dow |= 1
		dow &^= 1 << 7
	}
	return &Schedule{
		minute: minute,
		hour:   hour,
		dom:    dom,
		month:  month,
		dow:    dow,
		domAny: domAny,
		dowAny: dowAny,
		loc:    loc,
	}, nil
}

var monthNames = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var dayNames = map[string]int{
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
}

func parseField(raw string, min, max int, names map[string]int) (uint64, bool, error) {
	var mask uint64
	any := false
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(strings.ToLower(part))
		if part == "" {
			return 0, false, fmt.Errorf("empty list item")
		}
		if part == "*" {
			any = true
		}
		rangePart, step := part, 1
		if strings.Contains(part, "/") {
			pieces := strings.Split(part, "/")
			if len(pieces) != 2 {
				return 0, false, fmt.Errorf("invalid step %q", part)
			}
			rangePart = pieces[0]
			n, err := strconv.Atoi(pieces[1])
			if err != nil || n <= 0 {
				return 0, false, fmt.Errorf("invalid step %q", pieces[1])
			}
			step = n
		}
		var start, end int
		switch {
		case rangePart == "*":
			start, end = min, max
		case strings.Contains(rangePart, "-"):
			bounds := strings.Split(rangePart, "-")
			if len(bounds) != 2 {
				return 0, false, fmt.Errorf("invalid range %q", rangePart)
			}
			a, err := parseValue(bounds[0], names)
			if err != nil {
				return 0, false, err
			}
			b, err := parseValue(bounds[1], names)
			if err != nil {
				return 0, false, err
			}
			start, end = a, b
		default:
			v, err := parseValue(rangePart, names)
			if err != nil {
				return 0, false, err
			}
			start = v
			if strings.Contains(part, "/") {
				end = max
			} else {
				end = v
			}
		}
		if start < min || end > max || start > end {
			return 0, false, fmt.Errorf("value out of range [%d,%d]: %q", min, max, part)
		}
		for v := start; v <= end; v += step {
			mask |= 1 << uint(v)
		}
	}
	if mask == 0 {
		return 0, false, fmt.Errorf("empty field")
	}
	return mask, any, nil
}

func parseValue(raw string, names map[string]int) (int, error) {
	if v, ok := names[raw]; ok {
		return v, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid value %q", raw)
	}
	return n, nil
}

func has(mask uint64, v int) bool { return mask&(1<<uint(v)) != 0 }

// Next returns the first matching minute strictly after t.
func (s *Schedule) Next(t time.Time) time.Time {
	t = t.In(s.loc)
	candidate := t.Truncate(time.Minute)
	if !candidate.After(t) {
		candidate = candidate.Add(time.Minute)
	}
	// Five years covers every valid Gregorian recurrence.
	limit := candidate.AddDate(5, 0, 0)
	for candidate.Before(limit) {
		if !has(s.month, int(candidate.Month())) {
			candidate = time.Date(candidate.Year(), candidate.Month()+1, 1, 0, 0, 0, 0, s.loc)
			continue
		}
		if !s.dayMatches(candidate) {
			next := candidate.AddDate(0, 0, 1)
			candidate = time.Date(next.Year(), next.Month(), next.Day(), 0, 0, 0, 0, s.loc)
			continue
		}
		if !has(s.hour, candidate.Hour()) {
			next := candidate.Add(time.Hour)
			candidate = time.Date(next.Year(), next.Month(), next.Day(), next.Hour(), 0, 0, 0, s.loc)
			continue
		}
		if !has(s.minute, candidate.Minute()) {
			candidate = candidate.Add(time.Minute)
			continue
		}
		return candidate
	}
	return time.Time{}
}

func (s *Schedule) dayMatches(t time.Time) bool {
	domMatch := has(s.dom, t.Day())
	dowMatch := has(s.dow, int(t.Weekday()))
	switch {
	case s.domAny && s.dowAny:
		return true
	case s.domAny:
		return dowMatch
	case s.dowAny:
		return domMatch
	default:
		// Standard cron: when both are restricted, either field matching fires.
		return domMatch || dowMatch
	}
}
