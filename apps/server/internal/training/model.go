// Package training owns deterministic coach rules and independent API contracts.
package training

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"
)

const Generator = "training_plan/v3"
const ParameterVersion = "coach_parameters/v1"
const FeedbackVersion = "training_feedback/v1"
const MergeVersion = "training_merge/v2"

type Parameters struct {
	MaxSessionM     float64 `json:"maxSessionM"`
	Version         string  `json:"version"`
	Progression     float64 `json:"progression"`
	Deload          float64 `json:"deload"`
	LongShare       float64 `json:"longShare"`
	LongCeilingM    float64 `json:"longCeilingM"`
	LowReadiness    float64 `json:"lowReadiness"`
	ReadinessFactor float64 `json:"readinessFactor"`
	FeedbackFactor  float64 `json:"feedbackFactor"`
	HardSpacingDays int     `json:"hardSpacingDays"`
	MaxHardPerWeek  int     `json:"maxHardPerWeek"`
}

func V1Parameters() Parameters {
	return Parameters{30000, ParameterVersion, .05, .8, .35, 30000, 50, .8, .9, 2, 1}
}

type Goal struct {
	Type        string   `json:"type"`
	Date        string   `json:"date"`
	DistanceM   float64  `json:"distanceM"`
	TargetTimeS *float64 `json:"targetTimeS,omitempty"`
}
type ModelBinding struct {
	Assignment        string   `json:"assignment"`
	AssignmentVersion int64    `json:"assignmentVersion,omitempty"`
	ManifestSHA       string   `json:"manifestSHA,omitempty"`
	Model             string   `json:"model"`
	AsOf              string   `json:"asOf,omitempty"`
	Adapter           string   `json:"adapter"`
	Missing           []string `json:"missing,omitempty"`
}

// Config is versioned. An empty Version is the original fixed-length,
// goal-required plan (training_plan/v3). ConfigVersionV2 is the rolling,
// adaptive plan (training_plan/v4): the goal is optional, StartDate is only the
// Monday anchor of slot numbering and Weeks stays zero.
type Config struct {
	Version         string        `json:"version,omitempty"`
	StartDate       string        `json:"startDate"`
	Weeks           int           `json:"weeks,omitempty"`
	Goal            Goal          `json:"goal,omitzero"`
	AvailableDays   []int         `json:"availableDays"` // ISO Monday=1 ... Sunday=7
	LongRunDay      int           `json:"longRunDay"`
	BaselineWeeklyM *float64      `json:"baselineWeeklyM,omitempty"`
	PreviousLongM   *float64      `json:"previousLongM,omitempty"`
	BaselineWeeklyS *float64      `json:"baselineWeeklyS,omitempty"`
	ModelBinding    *ModelBinding `json:"modelBinding,omitempty"`
}

// HasGoal reports whether a v2 config carries a race goal.
func (c Config) HasGoal() bool { return c.Goal.Type != "" }

// V2 reports whether the config selects the adaptive generator.
func (c Config) V2() bool { return c.Version == ConfigVersionV2 }

// Generator revisions are recorded on every generation run. A rule change
// that alters the output for a frozen context takes a new revision; the
// family names above stay. Runs recorded under the bare family names were
// produced by earlier code (several rule sets) and are not replayable by
// this build.
const (
	GeneratorRevision   = Generator + ".1"   // schema4 v3 HR reference
	GeneratorV4Revision = GeneratorV4 + ".6" // daily remaining-week replanning on schedule deviations (.5: today stays frozen after today's run)
	PaceTargetPolicyV1  = "training-pace/1"
)

// GeneratorFor and ParameterVersionFor bind a plan to its generator lineage.
func GeneratorFor(c Config) string {
	if c.V2() {
		return GeneratorV4Revision
	}
	return GeneratorRevision
}
func ParameterVersionFor(c Config) string {
	if c.V2() {
		return ParameterVersionV3
	}
	return ParameterVersion
}

type Step struct {
	Kind      string `json:"kind"`
	DurationS int    `json:"durationS"`
	Effort    int    `json:"effort"`
	Repeats   int    `json:"repeats,omitempty"`
	RecoveryS int    `json:"recoveryS,omitempty"`
}
type Session struct {
	ID         string   `json:"sessionID"`
	Slot       int      `json:"slot"`
	Date       string   `json:"date"`
	Type       string   `json:"type"`
	Origin     string   `json:"origin"`
	Status     string   `json:"status"`
	DurationS  float64  `json:"durationS"`
	DistanceM  float64  `json:"distanceM"`
	Effort     int      `json:"effort"`
	TargetHR   *float64 `json:"targetHR,omitempty"`
	PaceSPerKM *float64 `json:"paceSPerKM,omitempty"`
	Notes      string   `json:"notes"`
	Steps      []Step   `json:"steps,omitempty"`
	Reasons    []string `json:"reasonCodes"`
	Modified   bool     `json:"modifiedByUser"`
	Conflicts  []string `json:"conflicts,omitempty"`
	// v4 only. Focus names the workout within its type (threshold, vo2max,
	// strides ...); Purpose is the fixed explanation code of that focus.
	Focus       string       `json:"focus,omitempty"`
	Purpose     string       `json:"purpose,omitempty"`
	ChangedFrom *ChangedFrom `json:"changedFrom,omitempty"`
	// Outcome annotates past days of a v4 plan from recorded runs: done,
	// partial, missed or extra (a run on a rest day). It is recomputed from
	// facts each generation; the prescription itself stays frozen.
	Outcome string `json:"outcome,omitempty"`
	// WatchWorkout is a response-only projection (DecorateEffectiveWatchWorkouts)
	// on current-plan routes; it is never generated, stored or hashed.
	WatchWorkout *WatchWorkout `json:"watchWorkout,omitempty"`
}

// ChangedFrom records what a v4 adaptation replaced on this day.
type ChangedFrom struct {
	Date      string  `json:"date"`
	Type      string  `json:"type"`
	Focus     string  `json:"focus,omitempty"`
	DurationS float64 `json:"durationS"`
	Reason    string  `json:"reasonCode"`
}
type RecoveryWindow struct {
	EvaluationAt int64   `json:"evaluationAtUs"`
	LowHours     float64 `json:"lowHours"`
	HighHours    float64 `json:"highHours"`
	OverflowLow  bool    `json:"overflowLow"`
	OverflowHigh bool    `json:"overflowHigh"`
}

type Signal struct {
	RecoveryWindow  *RecoveryWindow `json:"recoveryWindow,omitempty"`
	Mode            string          `json:"mode,omitempty"`
	EvidenceAt      *int64          `json:"evidenceAt,omitempty"`
	ValidBefore     *int64          `json:"validBefore,omitempty"`
	Confidence      *float64        `json:"confidence,omitempty"`
	SensitivityLow  *float64        `json:"sensitivityLow,omitempty"`
	SensitivityHigh *float64        `json:"sensitivityHigh,omitempty"`
	RunID           string          `json:"runID"`
	Generation      int64           `json:"generation"`
	Day             string          `json:"day"`
	Name            string          `json:"metric"`
	Algorithm       string          `json:"algorithm"`
	Version         string          `json:"algorithmVersion"`
	Quality         string          `json:"quality"`
	Value           *float64        `json:"value"`
}
type Workout struct {
	Metrics    []Signal `json:"metrics"`
	ID         string   `json:"workoutID"`
	RunID      string   `json:"runID"`
	Generation int64    `json:"generation"`
	Date       string   `json:"date"`
	DurationS  *float64 `json:"durationS"`
	DistanceM  *float64 `json:"distanceM"`
	Load       *float64 `json:"load"`
	// Load focus buckets of the run (rai.load_focus), when the stack has them.
	FocusLow       *float64 `json:"focusLowAU,omitempty"`
	FocusHigh      *float64 `json:"focusHighAU,omitempty"`
	FocusAnaerobic *float64 `json:"focusAnaerobicAU,omitempty"`
}

// PaceTargetSource freezes the running-fitness publication identity and
// evaluation-day verdict behind a training-pace/1 generation context.
type PaceTargetSource struct {
	PublishedDate  string   `json:"publishedDate,omitempty"`
	EvaluationDate string   `json:"evaluationDate"`
	RunID          string   `json:"runID,omitempty"`
	Generation     int64    `json:"generation,omitempty"`
	StackID        string   `json:"stackID,omitempty"`
	ManifestSHA    string   `json:"manifestSHA,omitempty"`
	Status         string   `json:"status,omitempty"`
	Freshness      string   `json:"freshness,omitempty"`
	ReasonCodes    []string `json:"reasonCodes,omitempty"`
}

type Context struct {
	PlanID               string            `json:"planID"`
	Timezone             string            `json:"timezone"`
	AsOf                 string            `json:"asOf"`
	ConfigRevision       int64             `json:"configRevision"`
	Config               Config            `json:"config"`
	Parameters           Parameters        `json:"parameters"`
	Workouts             []Workout         `json:"workouts"`
	ObservedModelBinding *ModelBinding     `json:"observedModelBinding,omitempty"`
	Signals              []Signal          `json:"signals"`
	Feedback             []Feedback        `json:"feedback"`
	PaceTargetPolicy     string            `json:"paceTargetPolicy,omitempty"`
	PaceTargetPolicyHash string            `json:"paceTargetPolicyHash,omitempty"`
	PaceTargetSource     *PaceTargetSource `json:"paceTargetSource,omitempty"`
	// v4 inputs. Coach replaces Parameters; the previous base supplies the
	// frozen past days and the week decisions already taken; overrides are
	// the user's active changes, which adaptation must not move.
	Coach            *CoachParameters `json:"coach,omitempty"`
	PreviousSessions []Session        `json:"previousSessions,omitempty"`
	PreviousWeeks    []WeekSummary    `json:"previousWeeks,omitempty"`
	Overrides        []Override       `json:"overrides,omitempty"`
}
type Base struct {
	Sessions        []Session `json:"sessions"`
	Recommendations []string  `json:"recommendations"`
	// v4 only: the generation day, the first day kept in the rolling window,
	// the plan mode, week summaries and the goal assessment.
	AsOf        string        `json:"asOf,omitempty"`
	WindowStart string        `json:"windowStart,omitempty"`
	Mode        string        `json:"mode,omitempty"`
	Weeks       []WeekSummary `json:"weeks,omitempty"`
	GoalStatus  *GoalStatus   `json:"goalStatus,omitempty"`
}
type Override struct {
	ID        string          `json:"overrideID"`
	SessionID string          `json:"sessionID"`
	Operation string          `json:"operation"`
	Path      string          `json:"path,omitempty"`
	Value     json.RawMessage `json:"value,omitempty"`
	TargetID  string          `json:"targetOverrideID,omitempty"`
	Revision  int64           `json:"revision"`
	Anchor    *Session        `json:"anchor,omitempty"`
	CreatedAt time.Time       `json:"createdAt"`
	UpdatedAt time.Time       `json:"updatedAt"`
	Status    string          `json:"status"`
}
type Effective struct {
	MergeVersion     string `json:"mergeVersion,omitempty"`
	ID               string `json:"effectiveVersionID"`
	Number           int64  `json:"version"`
	PlanID           string `json:"planID"`
	BaseID           string `json:"baseVersionID"`
	OverrideRevision int64  `json:"overrideRevision"`
	Timezone         string `json:"timezone"`
	Base
}
type Plan struct {
	Active           bool       `json:"active"`
	ID               string     `json:"planID"`
	Timezone         string     `json:"timezone"`
	ConfigRevision   int64      `json:"configRevision"`
	OverrideRevision int64      `json:"overrideRevision"`
	Config           Config     `json:"config"`
	Generation       int64      `json:"generation"`
	Status           string     `json:"status"`
	Effective        *Effective `json:"effective"`
	GenerationState  string     `json:"generationState"`
	LastErrorCode    string     `json:"lastErrorCode,omitempty"`
}
type CreateRequest struct {
	CommandID string `json:"commandID"`
	PlanID    string `json:"planID"`
	Config    Config `json:"config"`
}
type ChangeRequest struct {
	CommandID              string  `json:"commandID"`
	Operation              string  `json:"operation"`
	ExpectedConfigRevision int64   `json:"expectedConfigRevision"`
	Config                 *Config `json:"config,omitempty"`
}
type OverrideRequest struct {
	CommandID                string          `json:"commandID"`
	ExpectedOverrideRevision int64           `json:"expectedOverrideRevision"`
	OverrideID               string          `json:"overrideID"`
	SessionID                string          `json:"sessionID"`
	Operation                string          `json:"operation"`
	Path                     string          `json:"path,omitempty"`
	Value                    json.RawMessage `json:"value,omitempty"`
	TargetID                 string          `json:"targetOverrideID,omitempty"`
	Session                  *ManualSession  `json:"session,omitempty"`
}
type StartRequest struct {
	CommandID   string `json:"commandID"`
	ExecutionID string `json:"executionID"`
	PlanID      string `json:"planID"`
	EffectiveID string `json:"effectiveVersionID"`
	SessionID   string `json:"sessionID"`
	Scheduled   bool   `json:"scheduled"`
}
type ExecutionChange struct {
	CommandID        string `json:"commandID"`
	ExpectedRevision int64  `json:"expectedRevision"`
	Operation        string `json:"operation"`
	WorkoutID        string `json:"workoutID,omitempty"`
	Notes            string `json:"notes,omitempty"`
}
type Execution struct {
	ID          string     `json:"executionID"`
	PlanID      string     `json:"planID"`
	EffectiveID string     `json:"effectiveVersionID"`
	SessionID   string     `json:"sessionID"`
	Revision    int64      `json:"revision"`
	Status      string     `json:"status"`
	Snapshot    Session    `json:"snapshot"`
	StartedAt   *time.Time `json:"startedAt"`
	CompletedAt *time.Time `json:"completedAt"`
	WorkoutID   string     `json:"workoutID,omitempty"`
	Notes       string     `json:"notes"`
	Feedback    []Feedback `json:"feedback"`
}
type Comparison struct {
	Planned float64  `json:"planned"`
	Actual  *float64 `json:"actual"`
	Delta   *float64 `json:"delta"`
	Ratio   *float64 `json:"ratio"`
}
type Feedback struct {
	ID                string `json:"feedbackID,omitempty"`
	ExecutionID       string `json:"executionID"`
	ExecutionRevision int64  `json:"executionRevision"`
	Version           string `json:"algorithmVersion"`
	SourceRunID       string `json:"sourceRunID,omitempty"`
	// SourceEvidence is the input hash of the per-Workout model result the
	// comparison read (model_workout_results feature evidence). It is not an
	// analysis run, so it is stored beside source_run_id, not in it.
	SourceEvidence string     `json:"-"`
	Status         string     `json:"status"`
	Quality        string     `json:"quality"`
	Date           string     `json:"date"`
	Duration       Comparison `json:"duration"`
	Distance       Comparison `json:"distance"`
	ActualLoad     *float64   `json:"actualLoad"`
	Reasons        []string   `json:"reasonCodes"`
}
type Audit struct {
	Effective Effective  `json:"effective"`
	Base      Base       `json:"base"`
	Context   Context    `json:"context"`
	Overrides []Override `json:"overrides"`
}
type History struct {
	Versions []VersionSummary `json:"versions"`
	Next     int64            `json:"next"`
}
type LegacyHistory struct {
	Versions []Effective `json:"versions"`
	Next     int64       `json:"next"`
}

// Product reads have byte budgets in addition to item counts. Immutable array
// ordinals and version/revision numbers are stable cursors, never SQL offsets.
const PageBudget = 256 << 10
const SnapshotBudget = 1 << 20
const AuditEntryBudget = 32 << 10

type VersionSummary struct {
	ID               string    `json:"effectiveVersionID"`
	Number           int64     `json:"version"`
	PlanID           string    `json:"planID"`
	BaseID           string    `json:"baseVersionID"`
	OverrideRevision int64     `json:"overrideRevision"`
	MergeVersion     string    `json:"mergeVersion"`
	Timezone         string    `json:"timezone"`
	CreatedAt        time.Time `json:"createdAt"`
}
type AuditPage struct {
	Version   VersionSummary `json:"version"`
	Overrides []Override     `json:"overrides"`
	Next      int64          `json:"next"`
}
type DetailPage struct {
	Version  VersionSummary    `json:"version"`
	Section  string            `json:"section"`
	Metadata json.RawMessage   `json:"metadata"`
	Items    []json.RawMessage `json:"items"`
	Next     int64             `json:"next"`
}
type Input struct {
	Generation int64
	Plan       Plan
	Context    Context
	Executions []Execution
	Workouts   map[string]Workout
}

var ErrInsufficient = errors.New("insufficient_context")
var ErrInvalid = errors.New("invalid_training_input")

// ErrGeneratorFailed reports a generator bug (a recovered panic). Retrying the
// same input fails the same way, so the job is not retried.
var ErrGeneratorFailed = errors.New("training_generator_failed")

// StepError names the input step that failed and, for a database error, its
// SQLSTATE. It carries no input values, so it is safe to log.
type StepError struct {
	Step, SQLState string
	Err            error
}

func (e *StepError) Error() string { return "training " + e.Step + ": " + e.Err.Error() }
func (e *StepError) Unwrap() error { return e.Err }

func Finite(v float64) bool  { return !math.IsNaN(v) && !math.IsInf(v, 0) }
func Ptr(v float64) *float64 { return &v }
func Hash(v any) ([]byte, error) {
	b, e := json.Marshal(v)
	if e != nil {
		return nil, e
	}
	h := sha256.Sum256(b)
	return h[:], nil
}
func StableID(plan string, slot int) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("training_session/v1:%s:%d", plan, slot)))
	h[6] = (h[6] & 15) | 80
	h[8] = (h[8] & 63) | 128
	s := hex.EncodeToString(h[:16])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}
func (c Config) Validate(timezone string) error {
	switch c.Version {
	case "":
	case ConfigVersionV2:
		return c.validateV2(timezone)
	default:
		return ErrInvalid
	}
	loc, e := time.LoadLocation(timezone)
	if e != nil {
		return ErrInvalid
	}
	d, e := time.ParseInLocation("2006-01-02", c.StartDate, loc)
	if e != nil || d.Weekday() != time.Monday || c.Weeks < 4 || c.Weeks > 16 {
		return ErrInvalid
	}
	goal, e := time.ParseInLocation("2006-01-02", c.Goal.Date, loc)
	if e != nil || goal.Before(d) || !goal.Before(d.AddDate(0, 0, c.Weeks*7)) || c.Goal.Type != "running" || !Finite(c.Goal.DistanceM) || c.Goal.DistanceM < 1000 || c.Goal.DistanceM > 42195 {
		return ErrInvalid
	}
	if c.Goal.TargetTimeS != nil && (!Finite(*c.Goal.TargetTimeS) || *c.Goal.TargetTimeS < 60 || *c.Goal.TargetTimeS > 86400) {
		return ErrInvalid
	}
	days := map[int]bool{}
	for _, n := range c.AvailableDays {
		if n < 1 || n > 7 || days[n] {
			return ErrInvalid
		}
		days[n] = true
	}
	if len(days) < 2 || len(days) > 6 || !days[c.LongRunDay] {
		return ErrInvalid
	}
	if c.BaselineWeeklyM != nil && (!Finite(*c.BaselineWeeklyM) || *c.BaselineWeeklyM < 3000 || *c.BaselineWeeklyM > 160000) {
		return ErrInvalid
	}
	if c.PreviousLongM != nil && (!Finite(*c.PreviousLongM) || *c.PreviousLongM < 1000 || *c.PreviousLongM > 50000 || (c.BaselineWeeklyM != nil && *c.PreviousLongM > *c.BaselineWeeklyM)) {
		return ErrInvalid
	}
	return nil
}
func ValidateSession(s Session) error {
	if _, e := time.Parse("2006-01-02", s.Date); e != nil {
		return ErrInvalid
	}
	switch s.Type {
	case "REST", "EASY", "LONG", "TEMPO", "INTERVAL", "RECOVERY", "RACE":
	default:
		return ErrInvalid
	}
	// A race takes as long as its goal allows (a config target time may be up
	// to 24 hours); every other session is at most 6 hours.
	maxDuration := 21600.0
	if s.Type == "RACE" {
		maxDuration = 86400
	}
	if !Finite(s.DurationS) || s.DurationS < 0 || s.DurationS > maxDuration || !Finite(s.DistanceM) || s.DistanceM < 0 || s.DistanceM > 100000 || s.Effort < 0 || s.Effort > 10 || len(s.Notes) > 2000 {
		return ErrInvalid
	}
	if s.Type != "REST" && s.DurationS == 0 && s.DistanceM == 0 {
		return ErrInvalid
	}
	if s.Type == "REST" && (s.DurationS != 0 || s.DistanceM != 0 || s.Effort != 0) {
		return ErrInvalid
	}
	for _, v := range []struct {
		p      *float64
		lo, hi float64
	}{{s.TargetHR, 30, 240}, {s.PaceSPerKM, 120, 1800}} {
		if v.p != nil && (!Finite(*v.p) || *v.p < v.lo || *v.p > v.hi) {
			return ErrInvalid
		}
	}
	if len(s.Steps) > 8 {
		return ErrInvalid
	}
	totalStepS := 0
	// Easy and long runs may carry structure too (strides, a race-pace block
	// inside a long run); rest, recovery and race days never do.
	if len(s.Steps) > 0 && s.Type != "INTERVAL" && s.Type != "TEMPO" && s.Type != "EASY" && s.Type != "LONG" {
		return ErrInvalid
	}
	for _, v := range s.Steps {
		if v.Kind != "warmup" && v.Kind != "work" && v.Kind != "repeat" && v.Kind != "cooldown" {
			return ErrInvalid
		}
		if v.DurationS < 1 || v.DurationS > 7200 || v.Repeats < 0 || v.Repeats > 20 || v.RecoveryS < 0 || v.RecoveryS > 3600 || v.Effort < 0 || v.Effort > 10 {
			return ErrInvalid
		}
		if v.Kind == "repeat" {
			if v.Repeats < 1 || v.RecoveryS < 1 {
				return ErrInvalid
			}
			totalStepS += v.Repeats * (v.DurationS + v.RecoveryS)
		} else {
			if v.Repeats != 0 || v.RecoveryS != 0 {
				return ErrInvalid
			}
			totalStepS += v.DurationS
		}
	}
	if len(s.Steps) > 0 && s.DurationS != float64(totalStepS) {
		return ErrInvalid
	}
	return nil
}
func SortSessions(s []Session) {
	sort.Slice(s, func(i, j int) bool {
		if s[i].Date == s[j].Date {
			return s[i].ID < s[j].ID
		}
		return s[i].Date < s[j].Date
	})
}

// ManualSession is a write DTO; generated lineage and explanation fields cannot
// be supplied or silently discarded by the add-session API.
type ManualSession struct {
	ID         string   `json:"sessionID"`
	Date       string   `json:"date"`
	Type       string   `json:"type"`
	DurationS  float64  `json:"durationS"`
	DistanceM  float64  `json:"distanceM"`
	Effort     int      `json:"effort"`
	TargetHR   *float64 `json:"targetHR,omitempty"`
	PaceSPerKM *float64 `json:"paceSPerKM,omitempty"`
	Notes      string   `json:"notes"`
	Steps      []Step   `json:"steps,omitempty"`
}

func (m ManualSession) Prescription() Session {
	return Session{ID: m.ID, Date: m.Date, Type: m.Type, DurationS: m.DurationS, DistanceM: m.DistanceM, Effort: m.Effort, TargetHR: m.TargetHR, PaceSPerKM: m.PaceSPerKM, Notes: m.Notes, Steps: m.Steps}
}

func (s Session) IsScheduledUserQuality() bool {
	return s.Origin == "user_added" && s.Status == "scheduled" && (s.Type == "TEMPO" || s.Type == "INTERVAL")
}
