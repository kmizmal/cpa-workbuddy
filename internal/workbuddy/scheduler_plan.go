package workbuddy

import "time"

type dailyWindow struct {
	day        string
	start, end time.Time
}

func nextDailyWindow(now time.Time, anchor, completedDay string) dailyWindow {
	hour, minute, err := parseClockHHMM(anchor)
	if err != nil {
		hour, minute = 9, 0
	}
	// An evening anchor can still have a live window after midnight. Build
	// the anchor from the calendar date each time so DST doesn't shift it.
	day := now.AddDate(0, 0, -1)
	if day.Format(time.DateOnly) <= completedDay {
		if completed, err := time.ParseInLocation(time.DateOnly, completedDay, now.Location()); err == nil {
			day = completed.AddDate(0, 0, 1)
		}
	}
	jitter := AutoCheckinJitter * time.Second
	for {
		base := time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, day.Location())
		end := base.Add(jitter)
		if day.Format(time.DateOnly) > completedDay && end.After(now) {
			return dailyWindow{day: day.Format(time.DateOnly), start: base.Add(-jitter), end: end}
		}
		day = day.AddDate(0, 0, 1)
	}
}

type scheduledAccount struct {
	entry hostAuthEntry
	at    time.Time
}

func planScheduledAccounts(entries []hostAuthEntry, start, end time.Time, draw func(lo, hi int64) int64) []scheduledAccount {
	if end.Before(start) {
		return nil
	}
	slots := make([]scheduledAccount, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if entry.Disabled || entry.AuthIndex == "" {
			continue
		}
		if _, ok := seen[entry.AuthIndex]; ok {
			continue
		}
		seen[entry.AuthIndex] = struct{}{}
		slots = append(slots, scheduledAccount{entry: entry})
	}
	if len(slots) == 0 {
		return nil
	}
	span := end.Sub(start)
	if len(slots) == 1 {
		slots[0].at = start.Add(time.Duration(draw(0, int64(span))))
		return slots
	}
	// Shuffle the assignment so no account is always early or late. Draw
	// independently in each slot's middle half, leaving a guard band of
	// at least half a slot between adjacent accounts.
	for i := len(slots) - 1; i > 0; i-- {
		j := int(draw(0, int64(i)))
		slots[i], slots[j] = slots[j], slots[i]
	}
	width := span / time.Duration(len(slots))
	for i := range slots {
		lo := time.Duration(i) * width
		hi := lo + width
		if i == len(slots)-1 {
			hi = span
		}
		margin := (hi - lo) / 4
		slots[i].at = start.Add(time.Duration(draw(int64(lo+margin), int64(hi-margin))))
	}
	return slots
}
