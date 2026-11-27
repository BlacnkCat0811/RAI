package jobs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"log/slog"
	"sync"
	"time"

	"rai/server/internal/analysis"
	"rai/server/internal/modelmanifest"
	"rai/server/internal/syncing"
	"rai/server/internal/training"
)

type Queue interface {
	RequeueExpired(context.Context) (int, error)
	Claim(context.Context, []string) (analysis.Lease, error)
	Renew(context.Context, analysis.Lease) error
	FailAnalysis(context.Context, analysis.Lease, string, string, bool) error
	AdvanceAnalysisDay(context.Context, time.Time) error
}

// recoveryInterval is how often leases are recovered and the analysis day is
// advanced. claimErrorLogInterval rate-limits repeated claim-failure warnings
// while the database is unavailable. Variables only so tests can shorten them.
var (
	recoveryInterval      = 15 * time.Second
	claimErrorLogInterval = 15 * time.Second
)

// renewalRetry is the wait before retrying a renewal that failed for a
// transient reason. renewalGiveUp is how long after the last successful
// renewal the job is stopped when renewals keep failing: well inside the
// 60-second lease, so a job never runs on after another worker could claim
// it. Variables only so tests can shorten them.
var (
	renewalRetry  = 2 * time.Second
	renewalGiveUp = 45 * time.Second
)

// leaseGone reports a renewal refused for good: the lease was lost (expired,
// superseded or finished elsewhere) or the dataset was retired.
func leaseGone(err error) bool {
	var e *syncing.Error
	return errors.As(err, &e) && e.Status == 409
}

// The worker claims only the v2 model stack and training plans. The legacy
// analysis kinds (workout bundle, training_state, v1 candidate models) are
// retired: schema 53 no longer queues them.
var kinds = []string{"training.plan", modelmanifest.StackJobKind}

// Run uses one processing slot. The short poll waits on cancellation and the
// independent renewal loop cancels calculation immediately after lease loss.
//
// Run pins the whole run to one explicit as-of instant. It is only meant for
// deterministic harnesses; a long-lived worker must use RunWithClock, otherwise
// day advancement never moves past the instant the process started.
func Run(ctx context.Context, q Queue, log *slog.Logger, asOf time.Time) error {
	return RunWithClock(ctx, q, log, func() time.Time { return asOf })
}

// RunWithClock reads the clock again for every day advancement and every
// claimed job. One job still sees a single instant, so its calculation stays
// deterministic, but the instant moves forward between jobs and across
// midnight.
func RunWithClock(ctx context.Context, q Queue, log *slog.Logger, now func() time.Time) error {
	log.Info("worker_started", "handlers", len(kinds), "processing_slots", 1)
	// The caller closes the pool when this returns: wait for the ingest slot
	// to finish (or hand back) its current Workout first.
	var ingests sync.WaitGroup
	ingests.Add(1)
	go func() {
		defer ingests.Done()
		runWorkoutIngests(ctx, q, log)
	}()
	defer ingests.Wait()
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	recovery := time.NewTicker(recoveryInterval)
	defer recovery.Stop()
	recoverExpired := func() {
		n, e := q.RequeueExpired(ctx)
		if e != nil && ctx.Err() == nil {
			log.Warn("queue_recovery_failed", "reason", "database_unavailable")
		}
		if n > 0 {
			log.Info("leases_recovered", "count", n)
		}
		if e = q.AdvanceAnalysisDay(ctx, now().UTC()); e != nil && ctx.Err() == nil {
			log.Warn("analysis_day_advance_failed", "reason", "database_unavailable")
		}
	}
	recoverExpired()
	var lastClaimWarn time.Time
	for {
		if ctx.Err() != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-recovery.C:
			recoverExpired()
			continue
		case <-poll.C:
		}
		claimStart := time.Now()
		l, e := q.Claim(ctx, kinds)
		if e == nil {
			lastClaimWarn = time.Time{}
			log.Info("job_claim", "component", "worker", "operation", "claim", "status", "claimed", "duration_ms", time.Since(claimStart).Milliseconds())
			Process(ctx, q, l, log, now().UTC())
			continue
		}
		if errors.Is(e, sql.ErrNoRows) {
			lastClaimWarn = time.Time{}
			continue
		}
		if ctx.Err() == nil && (lastClaimWarn.IsZero() || time.Since(lastClaimWarn) >= claimErrorLogInterval) {
			lastClaimWarn = time.Now()
			log.Warn("job_claim_failed", "component", "worker", "operation", "claim", "reason", "database_unavailable")
		}
	}
}

// WorkoutIngestQueue is the independent UUID ingest slot. It shares the
// process with analysis but never waits for the analysis loop.
type WorkoutIngestQueue interface {
	ProcessNextWorkoutIngest(context.Context) (syncing.WorkoutIngestOutcome, error)
	RecoverExpiredWorkoutIngests(context.Context) (int, error)
}

func runWorkoutIngests(ctx context.Context, q Queue, log *slog.Logger) {
	ingest, ok := q.(WorkoutIngestQueue)
	if !ok {
		return
	}
	recoverExpired := func() {
		n, err := ingest.RecoverExpiredWorkoutIngests(ctx)
		if err != nil && ctx.Err() == nil {
			log.Warn("workout_ingest_recovery_failed", "reason", "database_unavailable")
		}
		if n > 0 {
			log.Info("workout_ingest_expired", "count", n)
		}
	}
	recoverExpired()
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	recovery := time.NewTicker(15 * time.Second)
	defer recovery.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-recovery.C:
			recoverExpired()
		default:
		}
		outcome, err := processIngest(ctx, ingest)
		if errors.Is(err, errIngestPanic) {
			// The claimed row keeps its lease; expiry recovery retries it and
			// the attempt limit ends it.
			log.Error("workout_ingest_panic", "component", "worker", "status", "FAILED")
		} else if err != nil {
			if ctx.Err() == nil {
				log.Warn("workout_ingest_processing_failed", "reason", "database_unavailable")
			}
		} else if outcome.Claimed {
			log.Info("workout_ingest", "component", "worker", "operation", "workout_ingest",
				"workout_hash", logIdentity(outcome.WorkoutID), "status", outcome.Status,
				"error_code", outcome.ErrorCode, "attempts", outcome.Attempts)
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
		}
	}
}

var errIngestPanic = errors.New("workout ingest panic")

// processIngest keeps a panic in one Workout import from stopping the process.
func processIngest(ctx context.Context, ingest WorkoutIngestQueue) (outcome syncing.WorkoutIngestOutcome, err error) {
	defer func() {
		if recover() != nil {
			outcome, err = syncing.WorkoutIngestOutcome{}, errIngestPanic
		}
	}()
	return ingest.ProcessNextWorkoutIngest(ctx)
}

// Process is also the deterministic single-claim integration/administrative
// harness. Algorithms remain in analysis; storage owns publication transactions.
//
// Production callers must pass one explicit as-of instant so the claimed job is
// evaluated against the same moment as day advancement.
func Process(ctx context.Context, q Queue, l analysis.Lease, log *slog.Logger, asOf time.Time) {
	defer recoverJob(ctx, q, l, log)
	processWithRenewal(ctx, q, l, log, 20*time.Second, asOf)
}

// generateTraining turns a generator panic into a non-retryable failure that
// FailTraining records against this run.
func generateTraining(c training.Context) (b training.Base, err error) {
	defer func() {
		if recover() != nil {
			b, err = training.Base{}, training.ErrGeneratorFailed
		}
	}()
	return training.Generate(c)
}

// recoverJob keeps a panic in one job (a bug hit by one dataset's input) from
// stopping the process. Without it the restarted worker claims the same job
// again and every other job waits behind the crash loop. The job is failed
// without retry; the panic value is not logged, it may carry input values.
func recoverJob(ctx context.Context, q Queue, l analysis.Lease, log *slog.Logger) {
	if recover() == nil {
		return
	}
	failCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	var err error
	if tq, ok := q.(TrainingQueue); ok && l.Kind == "training.plan" {
		err = tq.FailTraining(failCtx, l, "", training.ErrGeneratorFailed)
	} else {
		err = q.FailAnalysis(failCtx, l, "", "analysis_invalid_input", false)
	}
	if err != nil {
		log.Warn("job_panic_record_failed", "component", "worker", "reason", "database_unavailable")
	}
	log.Error("job_panic", "component", "worker", "kind", l.Kind, "job_hash", logIdentity(l.ID), "status", "FAILED")
}
func processWithRenewal(ctx context.Context, q Queue, l analysis.Lease, log *slog.Logger, renewEvery time.Duration, at time.Time) {
	elapsed := func() time.Duration { return time.Since(at) }
	name, algorithmErr := analysis.Algorithm(l.Kind)
	runCtx, cancel := context.WithCancel(ctx)
	renewalDone := make(chan struct{})
	stopRenewal := func() {
		cancel()
		<-renewalDone
	}
	defer stopRenewal()
	go func() {
		defer close(renewalDone)
		// The lease runs 60 seconds from the claim or the last renewal. A
		// lost lease or retired dataset (409) stops the job at once; any
		// other failure (a lock or statement timeout, a dropped connection)
		// is retried until the lease is close to expiring.
		last := time.Now()
		t := time.NewTimer(renewEvery)
		defer t.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-t.C:
			}
			e := q.Renew(runCtx, l)
			switch {
			case e == nil:
				last = time.Now()
				t.Reset(renewEvery)
			case runCtx.Err() != nil:
				return
			case leaseGone(e) || time.Since(last) >= renewalGiveUp:
				cancel()
				return
			default:
				t.Reset(renewalRetry)
			}
		}
	}()
	if l.Kind == modelmanifest.StackJobKind {
		status := "FAILED"
		var err error
		phaseCtx, phases := analysis.WithPhases(runCtx)
		if processor, ok := q.(interface {
			ProcessModelStack(context.Context, analysis.Lease, time.Time) (string, error)
		}); ok {
			status, err = processor.ProcessModelStack(phaseCtx, l, at)
		} else {
			err = &analysis.Failure{Code: "analysis_unsupported_algorithm"}
		}
		stopRenewal()
		if err != nil && ctx.Err() == nil {
			status = "FAILED"
			code, retryable := analysis.ErrorCode(err)
			failCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			if failErr := q.FailAnalysis(failCtx, l, "", code, retryable); failErr != nil && ctx.Err() == nil {
				log.Warn("analysis_failure_record_failed", "reason", "database_unavailable")
			}
			stop()
		}
		log.Info("model_stack_execution", "component", "worker", "status", status, "duration_ms", elapsed().Milliseconds(), "phases_ms", phases.String())
		return
	}
	if l.Kind == "training.plan" {
		status := "FAILED"
		var in training.Input
		id := ""
		var err error
		publicationDuration := time.Duration(0)
		stage := "load"
		tq, ok := q.(TrainingQueue)
		if ok {
			in, err = tq.LoadTraining(runCtx, l, at)
			if err == nil {
				stage = "start_run"
				id, err = tq.StartTrainingRun(runCtx, l, in)
			}
			var base training.Base
			if err == nil && in.Generation == l.TargetGeneration {
				stage = "generate"
				base, err = generateTraining(in.Context)
			}
			if err == nil {
				stage = "publish"
				publicationStart := elapsed()
				status, err = tq.PublishTraining(runCtx, l, id, in, base)
				publicationDuration = elapsed() - publicationStart
			}
		}
		stopRenewal()
		if err != nil {
			status = "FAILED"
		}
		if ok && err != nil && ctx.Err() == nil {
			failCtx, c := context.WithTimeout(ctx, 5*time.Second)
			if failErr := tq.FailTraining(failCtx, l, id, err); failErr != nil && ctx.Err() == nil {
				log.Warn("training_failure_record_failed", "reason", "database_unavailable")
			}
			c()
		}
		baseID, effectiveID := "", ""
		overrideCount := int64(0)
		if in.Plan.Effective != nil {
			baseID = in.Plan.Effective.BaseID
			effectiveID = in.Plan.Effective.ID
			overrideCount = in.Plan.OverrideRevision
		}
		if ok && status == "SUCCEEDED" && err == nil {
			logCtx, c := context.WithTimeout(ctx, 5*time.Second)
			b, e, n, readErr := tq.TrainingVersions(logCtx, l, id)
			c()
			if readErr == nil {
				baseID = b
				effectiveID = e
				overrideCount = n
			} else if ctx.Err() == nil {
				log.Warn("training_versions_read_failed", "reason", "database_unavailable")
			}
		}
		errorCode, failedStep, sqlState := "", "", ""
		if err != nil {
			errorCode = "training_failed"
			failedStep = stage
			var se *training.StepError
			if errors.As(err, &se) {
				failedStep, sqlState = stage+"."+se.Step, se.SQLState
			}
		}
		log.Info("training_execution", "component", "worker", "operation", "training", "error_code", errorCode, "failed_step", failedStep, "sqlstate", sqlState, "plan_hash", logIdentity(trainingPlanFromScope(l.ScopeKey)), "generation", l.TargetGeneration, "base_hash", logIdentity(baseID), "effective_hash", logIdentity(effectiveID), "job_hash", logIdentity(l.ID), "run_hash", logIdentity(id), "generator_version", training.GeneratorFor(in.Plan.Config), "override_count", overrideCount, "duration_ms", elapsed().Milliseconds(), "publication_ms", publicationDuration.Milliseconds(), "status", status)
		return
	}
	code := "analysis_unsupported_algorithm"
	if algorithmErr != nil {
		code, _ = analysis.ErrorCode(algorithmErr)
	}
	stopRenewal()
	failCtx, stop := context.WithTimeout(ctx, 5*time.Second)
	if failErr := q.FailAnalysis(failCtx, l, "", code, false); failErr != nil && ctx.Err() == nil {
		log.Warn("analysis_failure_record_failed", "reason", "database_unavailable")
	}
	stop()
	log.Info("analysis_execution", "component", "worker", "operation", "analysis", "error_code", code, "job_hash", logIdentity(l.ID), "scope_hash", logIdentity(l.ScopeKey), "generation", l.TargetGeneration, "algorithm", name, "duration_ms", elapsed().Milliseconds(), "status", "FAILED", "result_status", "FAILED")
}

// TrainingQueue extends the same queue with a distinct domain handler.
type TrainingQueue interface {
	TrainingVersions(context.Context, analysis.Lease, string) (string, string, int64, error)
	LoadTraining(context.Context, analysis.Lease, time.Time) (training.Input, error)
	StartTrainingRun(context.Context, analysis.Lease, training.Input) (string, error)
	PublishTraining(context.Context, analysis.Lease, string, training.Input, training.Base) (string, error)
	FailTraining(context.Context, analysis.Lease, string, error) error
}

func trainingPlanFromScope(scope string) string {
	if len(scope) > 5 {
		return scope[5:]
	}
	return ""
}

func logIdentity(value string) string {
	if value == "" {
		return ""
	}
	h := sha256.Sum256([]byte(value))
	return hex.EncodeToString(h[:])
}
