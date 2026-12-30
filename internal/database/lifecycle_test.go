package database

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

type lifecycleTx struct {
	pgx.Tx
	commitErr, rollbackErr error
	commits, rollbacks     int
	cleanupCanceled        bool
}

func (tx *lifecycleTx) Commit(context.Context) error {
	tx.commits++
	return tx.commitErr
}

func (tx *lifecycleTx) Rollback(ctx context.Context) error {
	tx.rollbacks++
	tx.cleanupCanceled = ctx.Err() != nil
	return tx.rollbackErr
}

func TestTransactionCleanupPreservesFailureAndCommitBoundary(t *testing.T) {
	callbackErr, commitErr := errors.New("callback failed"), errors.New("commit failed")
	for _, tc := range []struct {
		name                                      string
		callbackErr, commitErr, rollbackErr, want error
		commits, rollbacks                        int
	}{
		{"success", nil, nil, nil, nil, 1, 0},
		{"callback", callbackErr, nil, nil, callbackErr, 0, 1},
		{"commit", nil, commitErr, nil, commitErr, 1, 1},
		{"closed transaction", nil, commitErr, pgx.ErrTxClosed, commitErr, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tx := &lifecycleTx{commitErr: tc.commitErr, rollbackErr: tc.rollbackErr}
			err := finishTransaction(ctx, tx, func(pgx.Tx) error {
				cancel()
				return tc.callbackErr
			})
			if err != tc.want || tx.commits != tc.commits || tx.rollbacks != tc.rollbacks || tx.cleanupCanceled {
				t.Fatalf("error=%v commits=%d rollbacks=%d canceled cleanup=%t", err, tx.commits, tx.rollbacks, tx.cleanupCanceled)
			}
		})
	}
}

func TestTransactionCleanupPropagatesPanicAfterRollback(t *testing.T) {
	tx := &lifecycleTx{}
	cause := errors.New("callback panic")
	defer func() {
		if recovered := recover(); recovered != cause || tx.commits != 0 || tx.rollbacks != 1 {
			t.Fatalf("panic=%v commits=%d rollbacks=%d", recovered, tx.commits, tx.rollbacks)
		}
	}()
	_ = finishTransaction(context.Background(), tx, func(pgx.Tx) error { panic(cause) })
}

type gateScan struct {
	acquired bool
	err      error
}

func (r gateScan) Scan(dest ...any) error {
	*dest[0].(*bool) = r.acquired
	return r.err
}

func TestGateDistinguishesBusyAndScanError(t *testing.T) {
	sentinel := errors.New("scan failed")
	for _, tc := range []struct {
		row  gateScan
		want error
	}{
		{gateScan{acquired: true}, nil},
		{gateScan{}, ErrBackupGateBusy},
		{gateScan{err: sentinel}, sentinel},
	} {
		if err := checkGate(tc.row); err != tc.want {
			t.Fatalf("gate result = %v, want %v", err, tc.want)
		}
	}
}
