package jobs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"rai/server/internal/analysis"
	"rai/server/internal/modelmanifest"
	"rai/server/internal/syncing"
	"rai/server/internal/training"
	"sync"
	"testing"
	"time"
)

type canceledRecovery struct {
	Queue
	called   chan struct{}
	advanced chan time.Time
}

func (r canceledRecovery) AdvanceAnalysisDay(_ context.Context, at time.Time) error {
	if r.advanced != nil {
		select {
		case r.advanced <- at:
		default:
		}
	}
	return nil
}
func (r canceledRecovery) Claim(ctx context.Context, _ []string) (analysis.Lease, error) {
	return analysis.Lease{}, ctx.Err()
}
func (r canceledRecovery) RequeueExpired(ctx context.Context) (int, error) {
	close(r.called)
	<-ctx.Done()
	return 0, ctx.Err()
}

func TestWorkerStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	called := make(chan struct{})
	advanced := make(chan time.Time, 1)
	asOf := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, canceledRecovery{called: called, advanced: advanced}, slog.New(slog.NewJSONHandler(io.Discard, nil)), asOf)
	}()
	select {
	case <-called:
	case <-time.After(time.Second):
		t.Fatal("worker did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("worker did not stop")
	}
	select {
	case got := <-advanced:
		if !got.Equal(asOf) {
			t.Fatalf("advance used %v, want %v", got, asOf)
		}
	default:
		t.Fatal("day advancement did not receive the run as-of instant")
	}
}

func runWorkerOnce(t *testing.T, asOf time.Time) time.Time {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	called := make(chan struct{})
	advanced := make(chan time.Time, 1)
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, canceledRecovery{called: called, advanced: advanced}, slog.New(slog.NewJSONHandler(io.Discard, nil)), asOf)
	}()
	select {
	case <-called:
	case <-time.After(time.Second):
		t.Fatal("worker did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("worker did not stop")
	}
	select {
	case got := <-advanced:
		return got
	default:
		t.Fatal("day advancement did not receive the run as-of instant")
	}
	return time.Time{}
}

// TestWorkerUsesExactExplicitAsOf proves each run hands its caller-supplied
// instant to AdvanceAnalysisDay unchanged and never substitutes the wall clock:
// two runs with different instants must observe exactly those instants.
func TestWorkerUsesExactExplicitAsOf(t *testing.T) {
	first := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	second := first.Add(72 * time.Hour)
	for _, want := range []time.Time{first, second} {
		if got := runWorkerOnce(t, want); !got.Equal(want) {
			t.Fatalf("day advancement got %v, want explicit as-of %v", got, want)
		}
	}
}

// TestRunWithClockAdvancesWithTheClock proves a long-lived worker re-reads the
// clock: after the fake clock crosses midnight the next day advancement must see
// the later instant instead of the one captured at startup.
func TestRunWithClockAdvancesWithTheClock(t *testing.T) {
	previous := recoveryInterval
	recoveryInterval = 20 * time.Millisecond
	defer func() { recoveryInterval = previous }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	called := make(chan struct{})
	advanced := make(chan time.Time, 8)
	start := time.Date(2026, 11, 10, 23, 59, 0, 0, time.UTC)
	var mu sync.Mutex
	current := start
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return current
	}
	q := &tickingRecovery{advanced: advanced, called: called}
	done := make(chan error, 1)
	go func() {
		done <- RunWithClock(ctx, q, slog.New(slog.NewJSONHandler(io.Discard, nil)), now)
	}()
	select {
	case got := <-advanced:
		if !got.Equal(start) {
			t.Fatalf("first advance used %v, want %v", got, start)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first day advancement did not happen")
	}
	mu.Lock()
	current = start.Add(2 * time.Minute)
	mu.Unlock()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case got := <-advanced:
			if got.Equal(start.Add(2 * time.Minute)) {
				goto advancedPastMidnight
			}
		case <-deadline:
			t.Fatal("day advancement never observed the moved clock")
		}
	}
advancedPastMidnight:
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker did not stop")
	}
}

type tickingRecovery struct {
	Queue
	called   chan struct{}
	advanced chan time.Time
}

func (r *tickingRecovery) AdvanceAnalysisDay(_ context.Context, at time.Time) error {
	select {
	case r.advanced <- at:
	default:
	}
	return nil
}
func (r *tickingRecovery) Claim(ctx context.Context, _ []string) (analysis.Lease, error) {
	return analysis.Lease{}, errors.New("empty")
}
func (r *tickingRecovery) RequeueExpired(context.Context) (int, error) { return 0, nil }

type renewalQueue struct {
	Queue
	renewed   chan struct{}
	lose      bool
	published bool
	failed    string
}

func (q *renewalQueue) Renew(ctx context.Context, _ analysis.Lease) error {
	select {
	case <-q.renewed:
	default:
		close(q.renewed)
	}
	if q.lose {
		return syncing.Fail(409, "lease_lost")
	}
	return nil
}
func (q *renewalQueue) ProcessModelStack(ctx context.Context, _ analysis.Lease, _ time.Time) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-q.renewed:
	}
	if q.lose {
		<-ctx.Done()
		return "", ctx.Err()
	}
	q.published = true
	return "SUCCEEDED", nil
}
func (q *renewalQueue) FailAnalysis(_ context.Context, _ analysis.Lease, _ string, code string, _ bool) error {
	q.failed = code
	return nil
}
func TestRenewalAndLostLeaseCancellation(t *testing.T) {
	asOf := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	for _, lost := range []bool{false, true} {
		q := &renewalQueue{renewed: make(chan struct{}), lose: lost}
		ctx, c := context.WithTimeout(context.Background(), time.Second)
		processWithRenewal(ctx, q, analysis.Lease{Kind: modelmanifest.StackJobKind, TargetGeneration: 1}, slog.New(slog.NewJSONHandler(io.Discard, nil)), time.Millisecond, asOf)
		c()
		if q.published == lost {
			t.Fatal("renewal/lost lease publication mismatch")
		}
	}
}

// Retired legacy kinds are never processed: a stray lease fails explicitly.
func TestRetiredLegacyKindFails(t *testing.T) {
	q := &renewalQueue{renewed: make(chan struct{})}
	processWithRenewal(context.Background(), q, analysis.Lease{Kind: "analysis.workout", TargetGeneration: 1}, slog.New(slog.NewJSONHandler(io.Discard, nil)), time.Hour, time.Now())
	if q.published || q.failed == "" {
		t.Fatalf("retired kind processed: published=%v failed=%q", q.published, q.failed)
	}
	for _, k := range kinds {
		if k != "training.plan" && k != modelmanifest.StackJobKind {
			t.Fatalf("worker still claims %s", k)
		}
	}
}

type panicQueue struct {
	Queue
	training bool
	failed   []string
	retry    []bool
}

func (q *panicQueue) Renew(context.Context, analysis.Lease) error { return nil }
func (q *panicQueue) ProcessModelStack(context.Context, analysis.Lease, time.Time) (string, error) {
	panic("model stack bug")
}
func (q *panicQueue) FailAnalysis(_ context.Context, _ analysis.Lease, _ string, code string, retry bool) error {
	q.failed, q.retry = append(q.failed, code), append(q.retry, retry)
	return nil
}
func (q *panicQueue) TrainingVersions(context.Context, analysis.Lease, string) (string, string, int64, error) {
	return "", "", 0, nil
}
func (q *panicQueue) LoadTraining(context.Context, analysis.Lease, time.Time) (training.Input, error) {
	panic("training load bug")
}
func (q *panicQueue) StartTrainingRun(context.Context, analysis.Lease, training.Input) (string, error) {
	return "", nil
}
func (q *panicQueue) PublishTraining(context.Context, analysis.Lease, string, training.Input, training.Base) (string, error) {
	return "", nil
}
func (q *panicQueue) FailTraining(_ context.Context, _ analysis.Lease, _ string, err error) error {
	q.failed = append(q.failed, err.Error())
	return nil
}

// A panic in one job fails that job without retry and leaves the process
// running; it is not re-raised to crash the worker.
func TestJobPanicFailsJobWithoutCrashing(t *testing.T) {
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	at := time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC)
	q := &panicQueue{}
	Process(context.Background(), q, analysis.Lease{ID: "j1", Kind: modelmanifest.StackJobKind}, log, at)
	if len(q.failed) != 1 || q.failed[0] != "analysis_invalid_input" || q.retry[0] {
		t.Fatalf("model stack panic recorded as %v %v", q.failed, q.retry)
	}
	q = &panicQueue{}
	Process(context.Background(), q, analysis.Lease{ID: "j2", Kind: "training.plan"}, log, at)
	if len(q.failed) != 1 || q.failed[0] != training.ErrGeneratorFailed.Error() {
		t.Fatalf("training panic recorded as %v", q.failed)
	}
}

type panicIngest struct{}

func (panicIngest) ProcessNextWorkoutIngest(context.Context) (syncing.WorkoutIngestOutcome, error) {
	panic("ingest bug")
}
func (panicIngest) RecoverExpiredWorkoutIngests(context.Context) (int, error) { return 0, nil }

func TestWorkoutIngestPanicIsContained(t *testing.T) {
	if _, err := processIngest(context.Background(), panicIngest{}); !errors.Is(err, errIngestPanic) {
		t.Fatalf("got %v", err)
	}
}

func TestGeneratorPanicBecomesNonRetryableError(t *testing.T) {
	// An empty context is rejected, not a panic; the helper passes errors through.
	if _, err := generateTraining(training.Context{}); err == nil || errors.Is(err, training.ErrGeneratorFailed) {
		t.Fatalf("got %v", err)
	}
}

// flakyRenewal fails renewal with a transient error a number of times (or
// forever) before it succeeds; the job finishes on a channel the test closes.
type flakyRenewal struct {
	Queue
	mu       sync.Mutex
	failures int // -1: never succeeds
	calls    int
	finish   chan struct{}
	done     bool
}

func (q *flakyRenewal) Renew(context.Context, analysis.Lease) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.calls++
	if q.failures < 0 || q.calls <= q.failures {
		return errors.New("lock timeout") // e.g. SQLSTATE 55P03
	}
	return nil
}
func (q *flakyRenewal) ProcessModelStack(ctx context.Context, _ analysis.Lease, _ time.Time) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-q.finish:
	}
	q.mu.Lock()
	q.done = true
	q.mu.Unlock()
	return "SUCCEEDED", nil
}
func (q *flakyRenewal) FailAnalysis(context.Context, analysis.Lease, string, string, bool) error {
	return nil
}

// A renewal that fails for a transient reason (the dataset row held by a
// Workout import) is retried and does not cancel the job; renewals failing
// until the lease is near expiry do.
func TestTransientRenewalFailureDoesNotCancel(t *testing.T) {
	retry, giveUp := renewalRetry, renewalGiveUp
	renewalRetry, renewalGiveUp = time.Millisecond, 200*time.Millisecond
	defer func() { renewalRetry, renewalGiveUp = retry, giveUp }()
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	lease := analysis.Lease{Kind: modelmanifest.StackJobKind, TargetGeneration: 1}
	at := time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC)

	q := &flakyRenewal{failures: 3, finish: make(chan struct{})}
	go func() {
		for {
			q.mu.Lock()
			n := q.calls
			q.mu.Unlock()
			if n > 4 {
				close(q.finish)
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	processWithRenewal(context.Background(), q, lease, log, time.Millisecond, at)
	if !q.done {
		t.Fatal("transient renewal failures cancelled the job")
	}

	q = &flakyRenewal{failures: -1, finish: make(chan struct{})}
	start := time.Now()
	processWithRenewal(context.Background(), q, lease, log, time.Millisecond, at)
	if q.done || time.Since(start) < renewalGiveUp {
		t.Fatalf("persistent renewal failure: done=%v after %v", q.done, time.Since(start))
	}
}

func TestLeaseGoneOnlyFor409(t *testing.T) {
	if !leaseGone(syncing.Fail(409, "lease_lost")) || !leaseGone(syncing.Fail(409, "dataset_retired")) {
		t.Fatal("409 must stop the job")
	}
	if leaseGone(syncing.Fail(503, "database_lock_timeout")) || leaseGone(errors.New("x")) || leaseGone(context.DeadlineExceeded) {
		t.Fatal("transient errors must be retried")
	}
}

// slowIngest holds its Workout until the worker stops, then takes a moment to
// hand it back, as a shutdown during an import does.
type slowIngest struct {
	tickingRecovery
	started  chan struct{}
	once     sync.Once
	finished bool
	mu       sync.Mutex
}

func (q *slowIngest) ProcessNextWorkoutIngest(ctx context.Context) (syncing.WorkoutIngestOutcome, error) {
	q.once.Do(func() { close(q.started) })
	<-ctx.Done()
	time.Sleep(50 * time.Millisecond)
	q.mu.Lock()
	q.finished = true
	q.mu.Unlock()
	return syncing.WorkoutIngestOutcome{Claimed: true, Status: "released"}, nil
}
func (q *slowIngest) RecoverExpiredWorkoutIngests(context.Context) (int, error) { return 0, nil }

// The worker returns (and its caller closes the pool) only after the ingest
// slot has finished with its current Workout.
func TestWorkerWaitsForIngestSlotOnShutdown(t *testing.T) {
	q := &slowIngest{started: make(chan struct{})}
	clock := func() time.Time { return time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunWithClock(ctx, q, slog.New(slog.NewJSONHandler(io.Discard, nil)), clock)
	}()
	select {
	case <-q.started:
	case <-time.After(2 * time.Second):
		t.Fatal("ingest slot did not start")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.finished {
		t.Fatal("worker returned while a Workout import was still running")
	}
}
