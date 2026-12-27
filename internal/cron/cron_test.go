package cron

import (
	"strconv"
	"testing"
	"time"
)

func TestParseRangesStepsAndOr(t *testing.T) {
	sched, err := Parse("10-12 8 * * 1-5")
	if err != nil {
		t.Fatal(err)
	}
	if got := ints(sched.Minutes); got != "10,11,12" {
		t.Fatal(got)
	}
	if got := ints(sched.DOW); got != "1,2,3,4,5" {
		t.Fatal(got)
	}
	step, err := Parse("*/15 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	if got := ints(step.Minutes); got != "0,15,30,45" {
		t.Fatal(got)
	}
	part, err := Parse("1-10/3 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	if got := ints(part.Minutes); got != "1,4,7,10" {
		t.Fatal(got)
	}
	// Day-of-month and weekday both set: a day matches either field.
	either, err := Parse("0 0 1 * 1")
	if err != nil {
		t.Fatal(err)
	}
	sunday := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC) // not a Monday
	next, ok := either.Next(sunday.Add(-time.Minute), time.UTC)
	if !ok || !next.Equal(sunday) {
		t.Fatalf("dom %v %v", next, ok)
	}
	monday := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC) // not the 1st
	next, ok = either.Next(sunday, time.UTC)
	if !ok || !next.Equal(monday) {
		t.Fatalf("dow %v %v", next, ok)
	}
	next, ok = either.Next(monday, time.UTC)
	if !ok || next.Day() == 3 {
		t.Fatalf("skipped a non-match %v", next)
	}
}

func TestParseRejectsBadFields(t *testing.T) {
	for _, expr := range []string{"", "* * *", "60 * * * *", "*/0 * * * *", "1- * * * *"} {
		if _, err := Parse(expr); err == nil {
			t.Fatalf("accepted %q", expr)
		}
	}
}

func TestDescribeFallback(t *testing.T) {
	sched, err := Parse("1 2 3 4 5")
	if err != nil {
		t.Fatal(err)
	}
	if got := Describe(sched); got != "Custom schedule (1 2 3 4 5)" {
		t.Fatal(got)
	}
	step, err := Parse("*/15 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	if got := Describe(step); got != "Every 15 minutes" {
		t.Fatal(got)
	}
}

func TestTooFrequentBoundary(t *testing.T) {
	loc := time.UTC
	close, err := Parse("*/10 * * * *")
	if err != nil || !TooFrequent(close, loc) {
		t.Fatal(err)
	}
	ok, err := Parse("*/15 * * * *")
	if err != nil || TooFrequent(ok, loc) {
		t.Fatal(err)
	}
	daily, err := Parse("0 8 * * *")
	if err != nil || TooFrequent(daily, loc) {
		t.Fatal(err)
	}
}

func TestNextAcrossSpringForward(t *testing.T) {
	loc, err := time.LoadLocation("America/Denver")
	if err != nil {
		t.Fatal(err)
	}
	sched, err := Parse("0 8 * * *")
	if err != nil {
		t.Fatal(err)
	}
	before := time.Date(2026, 3, 7, 8, 0, 0, 0, loc)
	next, ok := sched.Next(before, loc)
	if !ok || next.Day() != 8 || next.Hour() != 8 {
		t.Fatalf("next %v %v", next, ok)
	}
	_, offBefore := before.Zone()
	_, offNext := next.Zone()
	if offBefore == offNext {
		t.Fatal("expected the spring-forward offset to change")
	}
}

func TestNextAndBetweenAcrossFallBackDST(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	// 2026-11-01 is fall-back day in America/New_York:
	// 05:00Z = 01:00 EDT, 06:00Z = 01:00 EST, 07:00Z = 02:00 EST.
	hourly, err := Parse("0 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 1, 6, 0, 0, 0, time.UTC).In(ny) // 01:00 EST (second pass)
	next, ok := hourly.Next(t0, ny)
	if !ok || !next.After(t0) {
		t.Fatalf("Next at fall-back returned non-advancing time %v for %v", next, t0)
	}
	want := time.Date(2026, 11, 1, 7, 0, 0, 0, time.UTC)
	if !next.Equal(want) {
		t.Fatalf("got %v, want %v", next.UTC(), want)
	}

	// Between across the fall-back window must return exactly 4 hourly fires, not 5000.
	after := time.Date(2026, 11, 1, 3, 59, 0, 0, time.UTC)
	until := time.Date(2026, 11, 1, 7, 0, 0, 0, time.UTC)
	fires := hourly.Between(after, until, ny)
	if len(fires) != 4 {
		t.Fatalf("expected 4 hourly fires across fall-back, got %d", len(fires))
	}
	for i := 1; i < len(fires); i++ {
		if !fires[i].After(fires[i-1]) {
			t.Fatalf("non-monotonic fire %d: %v <= %v", i, fires[i], fires[i-1])
		}
	}

	// Valid daily schedules in the 01:00-01:59 fall-back hour must not be rejected by TooFrequent.
	for _, expr := range []string{"0 1 * * *", "30 1 * * *"} {
		sched, err := Parse(expr)
		if err != nil {
			t.Fatal(err)
		}
		if TooFrequent(sched, ny) {
			t.Fatalf("TooFrequent falsely rejected %q in America/New_York", expr)
		}
	}
}

func TestNextImpossibleScheduleFastAndExactDSTParity(t *testing.T) {
	// Feb 31 never occurs; jumping by month/day must finish in milliseconds.
	impossible, err := Parse("0 0 31 2 *")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, ok := impossible.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.UTC); ok {
		t.Fatal("Feb 31 matched")
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("impossible schedule took too long: %v", elapsed)
	}

	// Verify exact parity with a minute-by-minute reference across tricky DST zones.
	refNext := func(s Schedule, base time.Time, loc *time.Location) (time.Time, bool) {
		cursor := base.UTC().Truncate(time.Minute).Add(time.Minute).In(loc)
		limit := cursor.AddDate(0, 2, 0)
		for !cursor.After(limit) {
			if s.matches(cursor) {
				return cursor, true
			}
			cursor = cursor.Add(time.Minute)
		}
		return time.Time{}, false
	}

	zones := []string{"UTC", "America/Denver", "America/New_York", "Australia/Lord_Howe", "America/Santiago"}
	exprs := []string{"0 0 * * *", "30 1 * * *", "15,45 2 * * *", "0 8 1 * 1", "*/15 * * * *"}
	starts := []time.Time{
		time.Date(2026, 3, 7, 23, 50, 0, 0, time.UTC),
		time.Date(2026, 10, 31, 23, 50, 0, 0, time.UTC),
		time.Date(2026, 4, 4, 14, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 3, 14, 0, 0, 0, time.UTC),
	}
	for _, z := range zones {
		loc, err := time.LoadLocation(z)
		if err != nil {
			t.Fatalf("zone %s: %v", z, err)
		}
		for _, expr := range exprs {
			s, err := Parse(expr)
			if err != nil {
				t.Fatal(err)
			}
			for _, st := range starts {
				got, gotOK := s.Next(st, loc)
				want, wantOK := refNext(s, st, loc)
				if gotOK != wantOK || !got.Equal(want) {
					t.Fatalf("zone=%s expr=%q start=%v: got (%v,%v) want (%v,%v)", z, expr, st, got, gotOK, want, wantOK)
				}
			}
		}
	}
}

func ints(vals []int) string {
	out := ""
	for i, v := range vals {
		if i > 0 {
			out += ","
		}
		out += strconv.Itoa(v)
	}
	return out
}
