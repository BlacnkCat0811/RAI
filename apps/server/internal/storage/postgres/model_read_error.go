package postgres

import (
	"errors"
	"time"

	am "rai/server/internal/athletemodel"
)

func modelReadError(err error, step string, start time.Time) error {
	if err == nil || errors.Is(err, am.ErrNotActivated) {
		return err
	}
	var existing *am.ReadError
	if errors.As(err, &existing) {
		return err
	}
	e := &am.ReadError{Step: step, DurationMS: time.Since(start).Milliseconds(), Err: err}
	var sqlErr interface{ SQLState() string }
	if errors.As(err, &sqlErr) {
		e.SQLState = sqlErr.SQLState()
	}
	return e
}
