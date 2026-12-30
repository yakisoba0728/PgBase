package membership

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ActiveWriterFleet reports the unexpired record-writer leases in the exact
// order and shape a rollout proof has to name them in. It is the read half of
// the operator surface: a transition re-reads this same set under its own
// locks and requires an exact match, so what an operator copies from here is
// what the transition will demand back.
//
// An empty fleet is reported as an empty slice rather than as the failure the
// transitions raise for it. Nothing has been decided at a read, and "no writer
// holds a lease" is the answer an operator needs in order to see that a
// transition would be refused.
func (s *Service) ActiveWriterFleet(ctx context.Context) ([]FleetMember, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	return runCommitted(ctx, s.pool.InTx, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) ([]FleetMember, error) {
		now, err := databaseTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		members, err := activeWriterFleet(ctx, tx, now)
		if errors.Is(err, ErrWriterFleetTooOld) {
			return nil, nil
		}
		return members, err
	})
}
