// Package jobs runs periodic background work correctly.
//
// The hand-written ticker loop it replaces is four lines, and each copy is a
// chance to omit one of the three things that make it safe:
//
//   - a **per-tick timeout**. A scheduler's ctx lives for the whole process, so
//     a call that never returns does not lose one sample — the tick never
//     completes, the loop never fires again, and the job is silently dead for
//     the rest of the process's life. No crash, no log line.
//   - **panic containment**. A panic on a bare `go` ends that goroutine forever,
//     or unrecovered takes the process with it.
//   - **a run at start**. A restart is when the work is most overdue, and a plain
//     ticker waits out a full interval first.
//
// [Job] is a plain struct: every knob is a field readable at the call site, and
// no scheduler object owns your goroutines.
package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/neodata-io/neokit/safe"
)

// Job is one piece of periodic work. The zero value is not runnable: Name,
// Every and Do are required.
type Job struct {
	// Name identifies the job in logs and in panic reports. Required.
	Name string

	// Every is the gap between runs. Required, and must be positive — see [Job.Run].
	Every time.Duration

	// Timeout bounds a single run. Zero means unbounded, which is almost always
	// wrong for anything touching a network: see the package doc. It is not
	// defaulted, because a silent default would be a policy this package has no
	// business setting — but an unbounded job that also has no cancellable Do is
	// the one failure mode with no external symptom.
	Timeout time.Duration

	// RunAtStart runs Do once immediately, before the first tick.
	RunAtStart bool

	// Do is the work. It must honour ctx: cancellation is how both shutdown and
	// Timeout reach it. Required.
	Do func(ctx context.Context) error

	// OnError handles a failed run. Nil logs at warn with the canonical error
	// key. A caller whose upstream is expected to be down sometimes uses this to
	// demote the noise — a job that ticks all day would otherwise emit an
	// identical warning on every tick for as long as the upstream is out.
	//
	// It gets the loop's context, live even when the run timed out, and a panic
	// in it is recovered like one in Do.
	OnError func(ctx context.Context, err error)

	// Log receives the job's own diagnostics. Nil means slog.Default().
	Log *slog.Logger
}

// Run drives the job until ctx is cancelled, then returns. It blocks.
//
// It panics if Every is not positive, matching [time.NewTicker]'s contract:
// treating it as "run once" would turn a periodic job into a one-shot with
// nothing to notice, the silent failure this package exists to remove.
func (j Job) Run(ctx context.Context) {
	j.validate()

	if j.RunAtStart && ctx.Err() == nil {
		j.tick(ctx)
	}

	ticker := time.NewTicker(j.Every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// A run that outlasted the interval leaves a tick waiting, and select
			// picks at random between it and a cancellation that arrived meanwhile.
			if ctx.Err() != nil {
				return
			}
			j.tick(ctx)
		}
	}
}

// validate panics on a job that cannot run.
func (j Job) validate() {
	if j.Every <= 0 {
		panic("jobs: Job.Every must be positive (job " + j.Name + ")")
	}
	if j.Do == nil {
		panic("jobs: Job.Do must be set (job " + j.Name + ")")
	}
}

// Start runs the job on a supervised background goroutine and returns
// immediately. app.Run joins that goroutine during teardown, before the
// application's own Close steps — so a job started this way finishes its write
// before the store it writes to closes.
//
// Use [Job.Run] directly when you own the goroutine — for instance to join it
// with a [safe.Group] of your own rather than the package-level default.
//
// It panics on an unusable job, as [Job.Run] does, and does so here rather than
// on the goroutine: the supervisor there would recover it and retry forever.
func (j Job) Start(ctx context.Context) {
	j.validate()
	safe.Go(ctx, "job:"+j.Name, func() { j.Run(ctx) })
}

// tick runs Do once: bounded, guarded, and never able to end the loop.
//
// The panic guard is what keeps a single bad run from stopping the schedule. A
// panic inside Do would otherwise unwind through Run and out of the goroutine —
// under safe.Go that respawns the whole job after a backoff, which loses the
// RunAtStart/ticker phase; recovering here keeps the loop's own state and simply
// skips the one run.
func (j Job) tick(ctx context.Context) {
	runTick(ctx, j.Name, j.Timeout, j.Do, j.OnError, func(err error) {
		j.logger().WarnContext(ctx, "background job failed", "job", j.Name, slog.Any("error", err))
	})
}

// runTick is one guarded run for Job and Daily. The error handler gets ctx,
// not the run's: after a timeout that one is already done.
func runTick(ctx context.Context, name string, timeout time.Duration,
	do func(context.Context) error, onError func(context.Context, error), warn func(error),
) {
	// A panic in do or in the handler is logged with a stack trace by safe.Do.
	safe.Do("job:"+name, func() {
		runCtx := ctx
		if timeout > 0 {
			var cancel context.CancelFunc
			runCtx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		err := do(runCtx)
		switch {
		case err == nil:
		case onError != nil:
			onError(ctx, err)
		default:
			warn(err)
		}
	})
}

func (j Job) logger() *slog.Logger {
	if j.Log != nil {
		return j.Log
	}
	return slog.Default()
}
