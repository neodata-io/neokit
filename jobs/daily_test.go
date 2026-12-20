package jobs

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// brussels is a zone with a real DST transition, which is the whole reason this
// type exists.
func brussels(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Brussels")
	if err != nil {
		t.Skipf("tzdata unavailable: %v", err)
	}
	return loc
}

func TestNextIsAlwaysStrictlyInTheFuture(t *testing.T) {
	loc := brussels(t)
	d := Daily{Hour: 8}

	cases := map[string]time.Time{
		"before the hour": time.Date(2026, 3, 10, 7, 59, 0, 0, loc),
		"exactly on it":   time.Date(2026, 3, 10, 8, 0, 0, 0, loc),
		"after it":        time.Date(2026, 3, 10, 8, 0, 1, 0, loc),
		"late at night":   time.Date(2026, 3, 10, 23, 59, 0, 0, loc),
	}
	for name, from := range cases {
		t.Run(name, func(t *testing.T) {
			next := d.Next(from)
			if !next.After(from) {
				t.Errorf("Next(%v) = %v, must be strictly after", from, next)
			}
			if next.Hour() != 8 || next.Minute() != 0 {
				t.Errorf("Next(%v) = %v, want 08:00 local", from, next)
			}
		})
	}
	// "Exactly on it" must roll to tomorrow, or a job that fires precisely on the
	// hour would re-fire in a tight loop.
	from := time.Date(2026, 3, 10, 8, 0, 0, 0, loc)
	if got := d.Next(from); got.Day() != 11 {
		t.Errorf("Next at exactly the hour = %v, want the next day", got)
	}
}

// The reason Daily exists. A 24h interval walks an hour off at each transition
// and never walks back; advancing by a calendar day holds the local time.
func TestNextHoldsTheLocalHourAcrossDST(t *testing.T) {
	loc := brussels(t)

	cases := []struct {
		name string
		from time.Time
	}{
		// Spring forward: 2026-03-29 02:00 → 03:00 CET→CEST.
		{"the day before spring forward", time.Date(2026, 3, 28, 9, 0, 0, 0, loc)},
		// Fall back: 2026-10-25 03:00 → 02:00 CEST→CET.
		{"the day before fall back", time.Date(2026, 10, 24, 9, 0, 0, 0, loc)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := Daily{Hour: 8}
			next := d.Next(tc.from)

			if next.Hour() != 8 {
				t.Errorf("Next(%v) = %v — the local hour drifted across the DST boundary", tc.from, next)
			}
			// And the naive alternative really would have been wrong, which is what
			// makes the calendar-day advance worth the code.
			if naive := tc.from.Add(24 * time.Hour); naive.Hour() == next.Hour() {
				t.Logf("note: +24h happens to agree here (%v)", naive)
			}
		})
	}
}

// Spring-forward at the exact missing hour: 02:30 does not exist on the
// transition day. Running late beats not running at all.
func TestNextSurvivesANonexistentLocalTime(t *testing.T) {
	loc := brussels(t)
	d := Daily{Hour: 2, Minute: 30}

	from := time.Date(2026, 3, 28, 12, 0, 0, 0, loc) // the day before
	next := d.Next(from)

	if !next.After(from) {
		t.Fatalf("Next(%v) = %v, must be in the future", from, next)
	}
	if next.Day() != 29 {
		t.Errorf("Next = %v, want the 29th", next)
	}
	// time.Date normalises the missing time forward rather than erroring.
	if next.Hour() != 3 && next.Hour() != 2 {
		t.Errorf("Next = %v, want it normalised into the surviving hour", next)
	}
}

// The wait must be measured entirely on the injected clock. It previously mixed
// the two — Next() from Daily.Now, the wait from time.Until on the real wall
// clock — so an injected clock produced a delay with no relation to the schedule
// it was injected to control.
func TestTheWaitIsMeasuredOnTheInjectedClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 30 minutes before the target, and deliberately years from the bubble's
		// own clock so a time.Until regression cannot pass by luck.
		start := time.Now()
		now := func() time.Time {
			return time.Date(2020, 1, 2, 7, 30, 0, 0, time.UTC).Add(time.Since(start))
		}
		var runs atomic.Int64
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go Daily{
			Name: "digest", Hour: 8, Log: quiet(), Now: now,
			Do: func(context.Context) error { runs.Add(1); return nil },
		}.Run(ctx)

		time.Sleep(30*time.Minute - time.Second)
		synctest.Wait()
		if got := runs.Load(); got != 0 {
			t.Fatalf("runs = %d a second before the target, want 0", got)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := runs.Load(); got != 1 {
			t.Errorf("runs = %d a second after the target, want 1", got)
		}
	})
}

// Off by default: a process restarting five times in an afternoon must not send
// five morning digests.
func TestRunAtStartIsOffByDefault(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var runs atomic.Int64
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		// Starts at 07:00 on the bubble's fake clock, so the next 08:00 is an hour off.
		start := time.Now()
		now := func() time.Time {
			return time.Date(2026, 3, 1, 7, 0, 0, 0, time.UTC).Add(time.Since(start))
		}
		go Daily{
			Name: "digest", Hour: 8, Log: quiet(), Now: now,
			Do: func(context.Context) error { runs.Add(1); return nil },
		}.Run(ctx)

		time.Sleep(time.Hour - time.Second)
		synctest.Wait()
		if runs.Load() != 0 {
			t.Errorf("runs = %d, want 0 — a daily job must not fire on boot by default", runs.Load())
		}
	})
}

func TestRunAtStartFiresImmediatelyWhenSet(t *testing.T) {
	var runs atomic.Int64
	ctx := t.Context()

	go Daily{
		Name: "compact", Hour: 3, RunAtStart: true, Log: quiet(),
		Do: func(context.Context) error { runs.Add(1); return nil },
	}.Run(ctx)

	waitFor(t, func() bool { return runs.Load() == 1 }, "the start run")
}

func TestDailyReturnsOnCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			Daily{Name: "d", Hour: 8, Log: quiet(), Do: func(context.Context) error { return nil }}.Run(ctx)
		}()

		synctest.Wait() // Run is parked on its timer
		cancel()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("Run did not return on cancellation — the timer is not being selected on")
		}
	})
}

func TestDailyStartPanicsAtTheCallSiteOnAnUnusableSchedule(t *testing.T) {
	cases := map[string]Daily{
		"hour too high": {Name: "d", Hour: 24, Do: func(context.Context) error { return nil }},
		"no Do":         {Name: "d", Hour: 8},
	}
	for name, d := range cases {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			defer func() {
				if recover() == nil {
					t.Error("Start must panic on an unusable schedule, not hand it to the supervisor")
				}
			}()
			d.Start(ctx)
		})
	}
}

// The timer counts elapsed time; the schedule is a wall-clock time. When the
// clock is stepped back the timer fires early, and a job that trusted it would
// run, find the target still ahead, and run again when the clock got there.
func TestDailyRunsOnceWhenTheClockStepsBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// One second before the 08:00 target; the test moves this clock by hand.
		base := time.Date(2026, 3, 1, 7, 59, 59, 0, time.UTC)
		var offset atomic.Int64
		clock := func() time.Time { return base.Add(time.Duration(offset.Load())) }

		var runs atomic.Int64
		ctx, cancel := context.WithCancel(t.Context())
		go Daily{
			Name: "digest", Hour: 8, Log: quiet(), Now: clock,
			Do: func(context.Context) error {
				runs.Add(1)
				offset.Store(int64(500 * time.Millisecond)) // stepped back during the run
				return nil
			},
		}.Run(ctx)

		// The one-second timer fires, but the wall clock has not moved.
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		if got := runs.Load(); got != 0 {
			t.Fatalf("runs = %d before the wall clock reached the target, want 0", got)
		}

		offset.Store(int64(time.Second)) // 08:00:00
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		if got := runs.Load(); got != 1 {
			t.Fatalf("runs = %d once the target was reached, want 1", got)
		}

		// The run left the clock at 07:59:59.5; let it pass 08:00 a second time.
		time.Sleep(time.Second)
		offset.Store(int64(2 * time.Second))
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := runs.Load(); got != 1 {
			t.Errorf("runs = %d, want 1 — the same day's target fired twice", got)
		}

		cancel()
		synctest.Wait()
	})
}

// A board without a battery clock boots hours behind and NTP steps it forward.
// One timer armed for the whole wait fired late by the size of the step.
func TestDailyFiresOnTimeAfterTheClockStepsForward(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		base := time.Date(2026, 3, 1, 18, 0, 0, 0, time.UTC) // 14 h before 08:00
		var skew atomic.Int64
		clock := func() time.Time {
			return base.Add(time.Since(start) + time.Duration(skew.Load()))
		}
		fired := make(chan time.Time, 1)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go Daily{
			Name: "digest", Hour: 8, Log: quiet(), Now: clock,
			Do: func(context.Context) error { fired <- clock(); return nil },
		}.Run(ctx)

		time.Sleep(time.Minute)
		skew.Store(int64(13 * time.Hour)) // now 07:01
		time.Sleep(time.Hour)
		synctest.Wait()
		select {
		case at := <-fired:
			want := time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC)
			if at.Before(want) || at.Sub(want) > time.Minute {
				t.Errorf("fired at %s, want within a minute of %s", at, want)
			}
		default:
			t.Errorf("not fired by %s, want 08:00", clock())
		}
		cancel()
		synctest.Wait()
	})
}

// OnError is part of the run the loop survives: a panic in it must not end Run,
// and it gets a context that is still live after the run timed out.
func TestDailyOnErrorIsGuardedAndGetsALiveContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		base := time.Date(2026, 3, 1, 7, 59, 0, 0, time.UTC)
		clock := func() time.Time { return base.Add(time.Since(start)) }
		var calls atomic.Int64
		var live atomic.Int64
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go Daily{
			Name: "digest", Hour: 8, Timeout: time.Second, Log: quiet(), Now: clock,
			Do: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
			OnError: func(ctx context.Context, err error) {
				calls.Add(1)
				if ctx.Err() == nil {
					live.Add(1)
				}
				panic("handler bug")
			},
		}.Run(ctx)

		time.Sleep(49 * time.Hour)
		synctest.Wait()
		if got := calls.Load(); got != 3 {
			t.Errorf("OnError ran %d times in three days, want 3", got)
		}
		if got := live.Load(); got != calls.Load() {
			t.Errorf("OnError got a live context %d of %d times", got, calls.Load())
		}
		cancel()
		synctest.Wait()
	})
}

func TestDailyDoesNotRunAfterCancellation(t *testing.T) {
	var runs atomic.Int64
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	Daily{
		Name: "d", Hour: 8, RunAtStart: true, Log: quiet(),
		Do: func(context.Context) error { runs.Add(1); return nil },
	}.Run(ctx)
	if got := runs.Load(); got != 0 {
		t.Errorf("runs = %d, want 0 on a context cancelled before Run", got)
	}
}

func TestDailyPanicsOnAnUnusableSchedule(t *testing.T) {
	cases := map[string]Daily{
		"hour too high":   {Name: "d", Hour: 24, Do: func(context.Context) error { return nil }},
		"hour negative":   {Name: "d", Hour: -1, Do: func(context.Context) error { return nil }},
		"minute too high": {Name: "d", Hour: 8, Minute: 60, Do: func(context.Context) error { return nil }},
		"no Do":           {Name: "d", Hour: 8},
	}
	for name, d := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("Run must panic on an unusable schedule")
				}
			}()
			d.Run(t.Context())
		})
	}
}

func BenchmarkDailyNext(b *testing.B) {
	d := Daily{Hour: 8}
	from := time.Date(2026, 3, 28, 9, 0, 0, 0, time.UTC)
	b.ReportAllocs()
	for b.Loop() {
		_ = d.Next(from)
	}
}
