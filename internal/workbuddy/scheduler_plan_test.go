package workbuddy

import (
	"testing"
	"time"
)

func TestScheduledAccountSlotsSpreadAcrossWindow(t *testing.T) {
	start := time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)
	end := start.Add(6 * time.Hour)
	entries := []hostAuthEntry{
		{AuthIndex: "a"}, {AuthIndex: "b"}, {AuthIndex: "c"},
		{AuthIndex: "a"}, {AuthIndex: "off", Disabled: true}, {},
	}
	draws := []bool{false, true, false, true, false}
	for _, highFirst := range []bool{false, true} {
		calls := 0
		slots := planScheduledAccounts(entries, start, end, func(lo, hi int64) int64 {
			high := draws[calls%len(draws)] != highFirst
			calls++
			if high {
				return hi
			}
			return lo
		})
		if len(slots) != 3 {
			t.Fatalf("want three eligible unique slots, got %+v", slots)
		}
		seen := map[string]bool{}
		for i, slot := range slots {
			idx := slot.entry.AuthIndex
			if (idx != "a" && idx != "b" && idx != "c") || seen[idx] {
				t.Fatalf("unexpected or duplicate account in slots: %+v", slots)
			}
			seen[idx] = true
			lo := start.Add(time.Duration(i)*2*time.Hour + 30*time.Minute)
			hi := lo.Add(time.Hour)
			if slot.at.Before(lo) || slot.at.After(hi) {
				t.Errorf("slot %d at %v, want [%v, %v]", i, slot.at, lo, hi)
			}
			if i > 0 && slot.at.Sub(slots[i-1].at) < time.Hour {
				t.Errorf("slots %d and %d are less than an hour apart: %+v", i-1, i, slots)
			}
		}
	}
}

func TestSingleAccountCanUseBothWindowBounds(t *testing.T) {
	start := time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)
	end := start.Add(6 * time.Hour)
	for _, high := range []bool{false, true} {
		want := start
		if high {
			want = end
		}
		slots := planScheduledAccounts([]hostAuthEntry{{AuthIndex: "a"}}, start, end, func(lo, hi int64) int64 {
			if high {
				return hi
			}
			return lo
		})
		if len(slots) != 1 || !slots[0].at.Equal(want) {
			t.Errorf("want single slot at %v, got %+v", want, slots)
		}
	}
}

func TestNextDailyWindowUsesAnchorDateAcrossMidnight(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, 11, 29, 0, 30, 0, 0, loc)
	for _, tc := range []struct {
		anchor, finished, wantDay string
		wantStart, wantEnd        time.Time
	}{
		{"23:00", "", "2026-11-28", now.Add(-4*time.Hour - 30*time.Minute), now.Add(90 * time.Minute)},
		{"23:00", "2026-11-28", "2026-11-29", now.Add(19*time.Hour + 30*time.Minute), now.Add(25*time.Hour + 30*time.Minute)},
		{"00:00", "", "2026-11-29", now.Add(-3*time.Hour - 30*time.Minute), now.Add(2*time.Hour + 30*time.Minute)},
	} {
		w := nextDailyWindow(now, tc.anchor, tc.finished)
		if w.day != tc.wantDay || !w.start.Equal(tc.wantStart) || !w.end.Equal(tc.wantEnd) {
			t.Errorf("anchor %s, finished %q: got %+v; want %s [%v, %v]", tc.anchor, tc.finished, w, tc.wantDay, tc.wantStart, tc.wantEnd)
		}
	}
	// A DST transition must not shift the next day's 09:00 anchor.
	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	now = time.Date(2026, 3, 7, 15, 0, 0, 0, newYork)
	w := nextDailyWindow(now, "09:00", "")
	want := time.Date(2026, 3, 8, 6, 0, 0, 0, newYork)
	if !w.start.Equal(want) || w.end.Sub(w.start) != 6*time.Hour {
		t.Errorf("DST rollover: got %+v, want six-hour window starting at %v", w, want)
	}
}
