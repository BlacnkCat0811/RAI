package athletemodel

import (
	"errors"

	rf "rai/server/internal/runfitness"
)

// Field tests (running-ability test centre). Every value is computed on the
// server from published state or the Workout's neutral features; the client
// only displays and maps the watch structure to WorkoutKit.

const (
	FieldTestGuideSchema      = "rai.field_test_guide/1"
	FieldTestSuggestionSchema = "rai.field_test_suggestion/1"
	FieldTestHistorySchema    = "rai.field_tests/1"
)

var (
	// ErrFieldTestProtocol: unknown protocol.
	ErrFieldTestProtocol = errors.New("field_test_protocol_invalid")
	// ErrRecentPerformance: user-entered recent result out of range.
	ErrRecentPerformance = errors.New("recent_performance_invalid")
	// ErrFeaturesNotReady: the Workout has no computable running features yet.
	ErrFeaturesNotReady = errors.New("features_not_ready")
)

// FieldTestGuideCheck is one preparation finding; it never blocks the test.
type FieldTestGuideCheck struct {
	Code  string `json:"code"`
	Level string `json:"level"` // ok | advice
}

// WatchGoal is a step goal: time (seconds), distance (meters) or open.
type WatchGoal struct {
	Type    string   `json:"type"`
	Seconds *float64 `json:"seconds,omitempty"`
	Meters  *float64 `json:"meters,omitempty"`
}

// WatchStep is one step; SpeedRange (m/s, average metric) is optional.
type WatchStep struct {
	Kind       string    `json:"kind"` // warmup | work | recovery | cooldown
	Goal       WatchGoal `json:"goal"`
	SpeedRange *rf.Range `json:"speedRange,omitempty"`
	Metric     string    `json:"speedMetric,omitempty"` // average | current
}

type WatchBlock struct {
	Iterations int         `json:"iterations"`
	Steps      []WatchStep `json:"steps"`
}

// WatchWorkout is the neutral structure of a guided Apple Watch workout. The
// client assigns the plan ID and maps it to WorkoutKit.
type WatchWorkout struct {
	DisplayName string       `json:"displayName"`
	Activity    string       `json:"activity"` // running
	Location    string       `json:"location"` // outdoor
	Warmup      *WatchStep   `json:"warmup,omitempty"`
	Blocks      []WatchBlock `json:"blocks"`
	Cooldown    *WatchStep   `json:"cooldown,omitempty"`
}

type FieldTestGuide struct {
	SchemaVersion string                `json:"schemaVersion"`
	Protocol      rf.TestProtocol       `json:"protocol"`
	Checks        []FieldTestGuideCheck `json:"checks"`
	Pacing        rf.TestPacing         `json:"pacing"`
	Due           string                `json:"due"` // never | not_due | due | overdue
	LastTestDay   string                `json:"lastTestDay,omitempty"`
	DaysSinceLast *int                  `json:"daysSinceLast"`
	WatchWorkout  WatchWorkout          `json:"watchWorkout"`
}

type FieldTestSuggestion struct {
	SchemaVersion string         `json:"schemaVersion"`
	WorkoutID     string         `json:"workoutID"`
	Fits          bool           `json:"fits"`
	Segment       rf.TestSegment `json:"segment"`
}

// FieldTestSnapshot is the running fitness and threshold of one published day.
type FieldTestSnapshot struct {
	Date              string   `json:"date"`
	ThresholdSpeedMPS *float64 `json:"thresholdSpeedMPS"`
	ThresholdPace     *float64 `json:"thresholdPaceSecondsPerKm"`
	ThresholdStatus   string   `json:"thresholdStatus"`
	ThresholdPaceBase string   `json:"thresholdPaceBasis,omitempty"`
	ThresholdHR       *float64 `json:"thresholdHeartRate"`
	ThresholdHRMethod string   `json:"thresholdHeartRateMethod,omitempty"`
	// ThresholdHRBasis: collecting | preliminary | supported | conflict; a
	// conflicted value is not a usable threshold heart rate.
	ThresholdHRBasis string `json:"thresholdHeartRateBasis,omitempty"`
	// Replayed: no clean publication of that day; the state was replayed at
	// its end (no threshold result).
	Replayed bool `json:"replayed,omitempty"`
	// Speed dimension (v6, Z5): what a six-minute speed test calibrates.
	SpeedMPS    *float64        `json:"speedMPS"`
	SpeedPace   *float64        `json:"speedPaceSecondsPerKm"`
	SpeedStatus string          `json:"speedStatus"`
	Predictions []rf.Prediction `json:"predictions"`
	Z4          *rf.Zone        `json:"z4,omitempty"`
	Z5          *rf.Zone        `json:"z5,omitempty"`
}

type FieldTestEntry struct {
	WorkoutID string         `json:"workoutID"`
	Day       string         `json:"day"`
	StartUs   int64          `json:"startUs"`
	EndUs     int64          `json:"endUs"`
	EffortID  string         `json:"effortID"`
	Protocol  string         `json:"protocol"`
	Segment   rf.TestSegment `json:"segment"`
	// Status: counted | limited | not_counted (the model's verdict on the
	// confirmed segment).
	Status string `json:"status"`
	// Updating: the finish day has no clean publication yet; After is absent.
	Updating bool               `json:"updating"`
	Before   *FieldTestSnapshot `json:"before"`
	After    *FieldTestSnapshot `json:"after"`
}

type FieldTestHistory struct {
	SchemaVersion string           `json:"schemaVersion"`
	Tests         []FieldTestEntry `json:"tests"`
}
