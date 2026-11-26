package postgres

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"rai/server/internal/hrref"
	"rai/server/internal/modelinput"
	"rai/server/internal/syncing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func (s *Store) CommitModelInput(ctx context.Context, p syncing.Principal, req modelinput.Request) (modelinput.Receipt, error) {
	if req.Kind == "revocation" || req.RevokesID != nil {
		return modelinput.Receipt{}, modelinput.ErrInvalid
	}
	c, err := modelinput.Validate(req, time.Now())
	if err != nil {
		return modelinput.Receipt{}, err
	}
	hash, err := hex.DecodeString(c.ContentHash)
	if err != nil {
		return modelinput.Receipt{}, err
	}
	if c.Kind == "workout_effort" {
		return s.commitWorkoutEffort(ctx, p, c, hash)
	}
	if c.Schema == modelinput.SchemaHRReferenceV3 {
		if !syncing.ValidID(p.DatasetID) || !syncing.ValidID(p.DeviceID) {
			return modelinput.Receipt{}, modelinput.ErrNotFound
		}
		tx, err := s.Pool.Begin(ctx)
		if err != nil {
			return modelinput.Receipt{}, err
		}
		defer tx.Rollback(ctx)
		var dataset string
		if err = tx.QueryRow(ctx, `SELECT id::text FROM datasets WHERE id=$1 AND retired_at IS NULL AND EXISTS(SELECT 1 FROM devices WHERE dataset_id=$1 AND id=$2 AND revoked_at IS NULL AND can_collect) FOR UPDATE`, p.DatasetID, p.DeviceID).Scan(&dataset); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return modelinput.Receipt{}, modelinput.ErrNotFound
			}
			return modelinput.Receipt{}, err
		}
		// Keep model_input_receipts behind the SECURITY DEFINER commit function:
		// check only whether this input ID already exists in athlete_model_inputs.
		// Retries skip current-state validation and let rai_commit_typed_model_input
		// verify immutability and replay the original receipt.
		var exists bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM athlete_model_inputs WHERE dataset_id=$1 AND id=$2)`, dataset, c.ID).Scan(&exists); err != nil {
			return modelinput.Receipt{}, err
		}
		if !exists {
			now := time.Now()
			through := time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
			if c.EffectiveThrough != nil {
				through = *c.EffectiveThrough
			}
			inputs, err := stackInputs(ctx, tx, dataset, now, stackInputQuery{from: c.EffectiveFrom, through: through, schemas: hrInputSchemas})
			if err != nil {
				return modelinput.Receipt{}, err
			}
			order := int64(1)
			for _, x := range inputs {
				order = max(order, x.Order+1)
			}
			candidate := stackInput{ID: c.ID, Kind: c.Kind, Schema: c.Schema, From: c.EffectiveFrom, Known: now, Through: c.EffectiveThrough, Order: order, Payload: c.Payload, Provenance: c.Provenance, Hash: c.ContentHash}
			inputs = append(inputs, candidate)
			// Check every affected boundary, including future settings; never copy prior
			// values into the immutable patch or make retry hashes depend on current state.
			boundaries := []time.Time{c.EffectiveFrom}
			for _, x := range inputs {
				if !x.From.Before(c.EffectiveFrom) && !x.From.After(through) {
					boundaries = append(boundaries, x.From)
				}
				if x.Through != nil && !x.Through.Before(c.EffectiveFrom) && !x.Through.After(through) {
					boundaries = append(boundaries, *x.Through)
				}
			}
			for _, at := range boundaries {
				saved := hrref.Saved(referenceEvents(inputs, at, now), at, now)
				if saved.MaxHR != nil && saved.RestingHR != nil && saved.RestingHR.ManualValue != nil && saved.MaxHR.Value <= saved.RestingHR.ManualValue.Value {
					return modelinput.Receipt{}, modelinput.ErrInvalid
				}
			}
		}
		receipt, err := writeTypedModelInput(ctx, tx, p, c.ID, c.Kind, c.EffectiveFrom, c.EffectiveThrough, c.SupersedesID, nil, c.Schema, hash, c.Payload, c.Provenance)
		if err != nil {
			return modelinput.Receipt{}, err
		}
		return receipt, tx.Commit(ctx)
	}
	return s.writeModelInput(ctx, p, c.ID, c.Kind, c.EffectiveFrom, c.EffectiveThrough, c.SupersedesID, nil,
		c.Schema, hash, c.Payload, c.Provenance)
}

func (s *Store) RevokeModelInput(ctx context.Context, p syncing.Principal, inputID, reason string) (modelinput.Receipt, error) {
	if !syncing.ValidID(inputID) || len(reason) > 200 {
		return modelinput.Receipt{}, modelinput.ErrInvalid
	}
	payload, err := json.Marshal(map[string]string{"reason": reason})
	if err != nil {
		return modelinput.Receipt{}, err
	}
	return s.writeModelInput(ctx, p, syncing.NewID(), "revocation", nil, nil, nil, &inputID, "", nil, payload, "")
}

func (s *Store) writeModelInput(ctx context.Context, p syncing.Principal, id, kind string, from any, through *time.Time, supersedes, revokes *string, schema string, hash, payload []byte, provenance string) (modelinput.Receipt, error) {
	return writeTypedModelInput(ctx, s.Pool, p, id, kind, from, through, supersedes, revokes, schema, hash, payload, provenance)
}

type modelInputWriter interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func writeTypedModelInput(ctx context.Context, q modelInputWriter, p syncing.Principal, id, kind string, from any, through *time.Time, supersedes, revokes *string, schema string, hash, payload []byte, provenance string) (modelinput.Receipt, error) {
	var out modelinput.Receipt
	if !syncing.ValidID(p.DatasetID) || !syncing.ValidID(p.DeviceID) {
		return out, modelinput.ErrNotFound
	}
	var receipt []byte
	err := q.QueryRow(ctx, `SELECT rai_commit_typed_model_input($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		p.DatasetID, p.DeviceID, id, kind, from, through, supersedes, revokes, schema, hash, payload, provenance).Scan(&receipt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			switch pgErr.Code {
			case "RA080":
				return out, modelinput.ErrNotFound
			case "RA042", "RA043", "RA081", "23505":
				return out, modelinput.ErrConflict
			case "RA082", "23514", "22P02", "22003":
				return out, modelinput.ErrInvalid
			}
		}
		return out, err
	}
	return out, json.Unmarshal(receipt, &out)
}
