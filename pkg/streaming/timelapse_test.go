package streaming

import (
	"reflect"
	"testing"
	"time"
)

func TestParseHours(t *testing.T) {
	start, end, err := parseHours("07:00-22:30")
	if err != nil || start != 7*time.Hour || end != 22*time.Hour+30*time.Minute {
		t.Fatalf("got %v %v %v", start, end, err)
	}
	// malformed or inverted windows must fail on config load
	for _, bad := range []string{"", "07:00", "7:00-22:00", "07:00-24:00", "22:00-07:00", "07:00-07:00", "07:00 - 22:00"} {
		if _, _, err := parseHours(bad); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
}

func TestTimelapseWindow(t *testing.T) {
	start, end, _ := parseHours("07:00-22:00")
	timelapse := &StreamTimelapse{start: start, end: end}
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04:05", s, timelapseLocation)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	// start is inclusive, end exclusive
	for s, want := range map[string]bool{
		"2025-01-15 06:59:59": false,
		"2025-01-15 07:00:00": true,
		"2025-01-15 21:59:59": true,
		"2025-01-15 22:00:00": false,
	} {
		if got := timelapse.InWindow(at(s)); got != want {
			t.Errorf("InWindow(%s) = %v, want %v", s, got, want)
		}
	}

	// the daily snapshot is updated from midnight and stops at the middle of the window, 14:30 here
	for s, want := range map[string]bool{
		"2025-01-15 00:00:00": true,
		"2025-01-15 06:59:59": true,
		"2025-01-15 07:00:00": true,
		"2025-01-15 14:29:59": true,
		"2025-01-15 14:30:00": false,
	} {
		if got := timelapse.BeforeMiddle(at(s)); got != want {
			t.Errorf("BeforeMiddle(%s) = %v, want %v", s, got, want)
		}
	}

	now := at("2025-01-15 12:00:00")
	if !timelapse.WindowOver("2025-01-14", now) || timelapse.WindowOver("2025-01-15", now) {
		t.Error("yesterday should be over, today at noon not")
	}
	if !timelapse.WindowOver("2025-01-15", at("2025-01-15 22:00:00")) {
		t.Error("today should be over at window end")
	}
}

func TestPruneSelect(t *testing.T) {
	dates := func(entries []timelapseEntry) (out []string) {
		for _, e := range entries {
			out = append(out, e.date)
		}
		return out
	}
	entries := []timelapseEntry{
		{date: "2025-01-03", size: 10},
		{date: "2025-01-01", size: 10},
		{date: "2025-01-02", size: 10},
		{date: "2025-01-04", size: 10},
	}

	// age only
	if got := dates(pruneSelect(entries, "2025-01-03", 1000, 100, 0)); !reflect.DeepEqual(got, []string{"2025-01-01", "2025-01-02"}) {
		t.Errorf("age: %v", got)
	}
	// size cap drops oldest first until total fits
	if got := dates(pruneSelect(entries, "2000-01-01", 25, 100, 0)); !reflect.DeepEqual(got, []string{"2025-01-01", "2025-01-02"}) {
		t.Errorf("size: %v", got)
	}
	// free disk floor counts freed bytes of each deletion
	if got := dates(pruneSelect(entries, "2000-01-01", 1000, 5, 20)); !reflect.DeepEqual(got, []string{"2025-01-01", "2025-01-02"}) {
		t.Errorf("free: %v", got)
	}
	// nothing to do
	if got := pruneSelect(entries, "2000-01-01", 1000, 100, 0); len(got) != 0 {
		t.Errorf("none: %v", dates(got))
	}
	// cutoff from keep duration in sarajevo time
	now := time.Date(2025, 1, 15, 23, 30, 0, 0, time.UTC) // already 00:30 on the 16th in sarajevo
	if got := timelapseCutoff(now, 48*time.Hour); got != "2025-01-14" {
		t.Errorf("cutoff: %s", got)
	}
}
