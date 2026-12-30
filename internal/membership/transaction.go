package membership

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/yakisoba0728/PgBase/internal/database"
)

type transactionRunner func(context.Context, pgx.TxOptions, func(pgx.Tx) error) error

// runCommitted retries the entire transaction. An attempt may produce a
// receipt and still fail at commit, so only publish its value after InTx
// succeeds. No state from one attempt is visible to the next.
func runCommitted[T any](ctx context.Context, run transactionRunner, opts pgx.TxOptions, fn func(pgx.Tx) (T, error)) (T, error) {
	var committed T
	err := database.Retry(ctx, func() error {
		var attempt T
		err := run(ctx, opts, func(tx pgx.Tx) error {
			var err error
			attempt, err = fn(tx)
			return err
		})
		if err == nil {
			committed = attempt
		}
		return err
	}, nil)
	return committed, err
}

// Pin the schema before inspecting the installation on each retry. Cutover
// takes the exclusive pin for its barrier and the shared one for its snapshot.
// Bootstrap and lease renewal have different lock orders and bypass this step.
func runPinned[T any](ctx context.Context, s *Service, opts pgx.TxOptions,
	pin func(context.Context, pgx.Tx) error, fn func(pgx.Tx) (T, error),
) (T, error) {
	return runCommitted(ctx, s.pool.InTx, opts, func(tx pgx.Tx) (T, error) {
		var zero T
		if err := pin(ctx, tx); err != nil {
			return zero, err
		}
		if err := requireCompleteInstallation(ctx, tx); err != nil {
			return zero, err
		}
		return fn(tx)
	})
}

// Once cutover is complete, state changes serialize on the capability row.
// Cutover itself locks the collection counters first and cannot use this path.
func updateCapability[T any](ctx context.Context, s *Service, opts pgx.TxOptions,
	fn func(pgx.Tx, Status) (T, error),
) (T, error) {
	var zero T
	if err := s.ready(); err != nil {
		return zero, err
	}
	return runPinned(ctx, s, opts, pinSchemaShared, func(tx pgx.Tx) (T, error) {
		status, err := statusForUpdate(ctx, tx)
		if err != nil {
			return zero, err
		}
		return fn(tx, status)
	})
}
