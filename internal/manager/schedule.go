package manager

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

func ParseWakeSpec(now time.Time, spec string) (time.Time, error) {
	s := strings.TrimSpace(spec)
	if s == "" {
		return time.Time{}, fmt.Errorf("empty wake spec")
	}
	if d, err := parseDuration(s); err == nil {
		if d <= 0 {
			return time.Time{}, fmt.Errorf("duration must be positive")
		}
		return now.Add(d), nil
	}
	fields := strings.Fields(s)
	if len(fields) != 5 {
		return time.Time{}, fmt.Errorf("invalid duration or 5-field cron: %q", s)
	}
	mins, err := parseCronField(fields[0], 0, 59)
	if err != nil {
		return time.Time{}, fmt.Errorf("minute: %w", err)
	}
	hours, err := parseCronField(fields[1], 0, 23)
	if err != nil {
		return time.Time{}, fmt.Errorf("hour: %w", err)
	}
	doms, err := parseCronField(fields[2], 1, 31)
	if err != nil {
		return time.Time{}, fmt.Errorf("dom: %w", err)
	}
	mons, err := parseCronField(fields[3], 1, 12)
	if err != nil {
		return time.Time{}, fmt.Errorf("month: %w", err)
	}
	dows, err := parseCronField(fields[4], 0, 6)
	if err != nil {
		return time.Time{}, fmt.Errorf("dow: %w", err)
	}
	domWild := fields[2] == "*"
	dowWild := fields[4] == "*"

	cand := now.UTC().Truncate(time.Minute).Add(time.Minute)
	limit := cand.AddDate(2, 0, 0)
	for cand.Before(limit) {
		if !mons[int(cand.Month())] {
			cand = time.Date(cand.Year(), cand.Month()+1, 1, 0, 0, 0, 0, time.UTC)
			continue
		}
		domMatch := doms[cand.Day()]
		dowMatch := dows[int(cand.Weekday())]
		dayOK := false
		if domWild || dowWild {
			dayOK = domMatch && dowMatch
		} else {
			dayOK = domMatch || dowMatch
		}
		if !dayOK {
			cand = time.Date(cand.Year(), cand.Month(), cand.Day()+1, 0, 0, 0, 0, time.UTC)
			continue
		}
		if !hours[cand.Hour()] {
			cand = cand.Add(time.Duration(60-cand.Minute()) * time.Minute)
			continue
		}
		if !mins[cand.Minute()] {
			cand = cand.Add(time.Minute)
			continue
		}
		return cand, nil
	}
	return time.Time{}, fmt.Errorf("no matching time found for cron %q", s)
}

func parseDuration(s string) (time.Duration, error) {
	if strings.HasSuffix(s, "d") {
		n, err := strconv.ParseFloat(strings.TrimSuffix(s, "d"), 64)
		if err != nil {
			return 0, err
		}
		return time.Duration(n * float64(24*time.Hour)), nil
	}
	return time.ParseDuration(s)
}

func parseCronField(field string, minVal, maxVal int) (map[int]bool, error) {
	out := make(map[int]bool)
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("empty element")
		}
		step := 1
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			s, err := strconv.Atoi(part[idx+1:])
			if err != nil || s <= 0 {
				return nil, fmt.Errorf("invalid step in %q", part)
			}
			step = s
			part = part[:idx]
		}
		lo, hi := minVal, maxVal
		if part != "*" {
			if idx := strings.IndexByte(part, '-'); idx >= 0 {
				a, err := strconv.Atoi(part[:idx])
				if err != nil {
					return nil, fmt.Errorf("invalid range start %q", part)
				}
				b, err := strconv.Atoi(part[idx+1:])
				if err != nil {
					return nil, fmt.Errorf("invalid range end %q", part)
				}
				lo, hi = a, b
			} else {
				a, err := strconv.Atoi(part)
				if err != nil {
					return nil, fmt.Errorf("invalid value %q", part)
				}
				if a == 7 && maxVal == 6 {
					a = 0
				}
				lo = a
				if step == 1 {
					hi = a
				}
			}
		}
		if maxVal == 6 && hi == 7 {
			hi = 6
		}
		if lo < minVal || hi > maxVal || lo > hi {
			return nil, fmt.Errorf("out of bounds %q", part)
		}
		for v := lo; v <= hi; v += step {
			out[v] = true
		}
	}
	return out, nil
}
