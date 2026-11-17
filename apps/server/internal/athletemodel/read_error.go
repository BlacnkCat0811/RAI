package athletemodel

// ReadError exposes bounded diagnostics, never the underlying database message
// (which can contain health values, SQL parameters or credentials).
type ReadError struct {
	Step       string
	SQLState   string
	DurationMS int64
	Err        error
}

func (e *ReadError) Error() string { return "athlete read failed: " + e.Step }
func (e *ReadError) Unwrap() error { return e.Err }
