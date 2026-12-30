package membership

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

func (s *Service) PromoteReady(ctx context.Context) (ReadyReceipt, error) {
	return updateCapability(ctx, s, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx, status Status) (ReadyReceipt, error) {
		if status.State == StateReady && status.ReadyAt != nil {
			if status.readyCollections == nil {
				return ReadyReceipt{}, ErrInvalidState
			}
			collections := int(*status.readyCollections)
			if collections < 0 || int64(collections) != *status.readyCollections {
				return ReadyReceipt{}, ErrInvalidState
			}
			return ReadyReceipt{
				Generation: status.Generation, Collections: collections, ReadyAt: *status.ReadyAt,
			}, nil
		}
		if err := requireState(status, StateDualWrite, 4); err != nil || status.Generation < 1 ||
			status.MinimumWriterVersion != WriterA {
			return ReadyReceipt{}, ErrInvalidState
		}
		now, err := databaseTime(ctx, tx)
		if err != nil {
			return ReadyReceipt{}, err
		}
		var collections, incomplete int
		if err := tx.QueryRow(ctx, `select count(*), count(*) filter (
				where state <> 'ready' or generation <> $1 or completed_at is null or
				validated_base_count is null or validated_sidecar_count is null or
				validated_base_count <> validated_sidecar_count)
				from pgbase_meta.record_membership_backfills`, status.Generation).Scan(&collections, &incomplete); err != nil {
			return ReadyReceipt{}, fmt.Errorf("validate record membership backfill readiness: %w", err)
		}
		var catalogCollections int
		if err := tx.QueryRow(ctx, `select count(*) from pgbase_meta.collections`).Scan(&catalogCollections); err != nil {
			return ReadyReceipt{}, err
		}
		if incomplete != 0 || collections != catalogCollections {
			return ReadyReceipt{}, ErrBackfillIncomplete
		}
		tag, err := tx.Exec(ctx, `update pgbase_meta.record_membership_capability
				set state = 'ready', ready_at = $1, ready_collection_count = $2,
				updated_at = $1 where singleton`, now, collections)
		if err := rowsAffectedOne(tag, err, "promote record membership ready"); err != nil {
			return ReadyReceipt{}, err
		}
		return ReadyReceipt{Generation: status.Generation, Collections: collections, ReadyAt: now}, nil
	})
}

func (s *Service) EnableV5(ctx context.Context, proof FleetProof) (ActivationReceipt, error) {
	return updateCapability(ctx, s, pgx.TxOptions{}, func(tx pgx.Tx, status Status) (ActivationReceipt, error) {
		if status.State == StateReady && status.CursorIssueVersion == 5 &&
			status.V5EnabledAt != nil && status.DecodeV4Until != nil {
			return ActivationReceipt{
				Generation: status.Generation, MinimumWriterVersion: status.MinimumWriterVersion,
				CursorIssueVersion: 5, EnabledAt: *status.V5EnabledAt,
				DecodeV4Until: *status.DecodeV4Until,
			}, nil
		}
		if err := requireState(status, StateReady, 4); err != nil || status.V4RetiredAt != nil {
			return ActivationReceipt{}, ErrInvalidState
		}
		now, err := databaseTime(ctx, tx)
		if err != nil {
			return ActivationReceipt{}, err
		}
		if err := verifyFleetProof(ctx, tx, proof, WriterB, now); err != nil {
			return ActivationReceipt{}, err
		}
		decodeUntil := now.Add(CursorTTL)
		tag, err := tx.Exec(ctx, `update pgbase_meta.record_membership_capability set
				minimum_writer_version = $1, cursor_issue_version = 5,
				v5_enabled_at = $2, v4_decode_until = $3, updated_at = $2
				where singleton`, WriterB, now, decodeUntil)
		if err := rowsAffectedOne(tag, err, "enable cursor v5"); err != nil {
			return ActivationReceipt{}, err
		}
		return ActivationReceipt{
			Generation: status.Generation, MinimumWriterVersion: WriterB,
			CursorIssueVersion: 5, EnabledAt: now, DecodeV4Until: decodeUntil,
		}, nil
	})
}

func (s *Service) DisableV5(ctx context.Context) (RollbackReceipt, error) {
	return updateCapability(ctx, s, pgx.TxOptions{}, func(tx pgx.Tx, status Status) (RollbackReceipt, error) {
		if status.State == StateReady && status.CursorIssueVersion == 4 &&
			status.V5EnabledAt == nil && status.DecodeV4Until == nil && status.V4RetiredAt == nil {
			return RollbackReceipt{
				Generation: status.Generation, MinimumWriterVersion: status.MinimumWriterVersion,
				CursorIssueVersion: 4, RolledBackAt: status.UpdatedAt,
			}, nil
		}
		if err := requireState(status, StateReady, 5); err != nil || status.V4RetiredAt != nil {
			return RollbackReceipt{}, ErrInvalidState
		}
		now, err := databaseTime(ctx, tx)
		if err != nil {
			return RollbackReceipt{}, err
		}
		tag, err := tx.Exec(ctx, `update pgbase_meta.record_membership_capability set
				minimum_writer_version = $1, cursor_issue_version = 4,
				v5_enabled_at = null, v4_decode_until = null, updated_at = $2
				where singleton`, WriterA, now)
		if err := rowsAffectedOne(tag, err, "disable cursor v5"); err != nil {
			return RollbackReceipt{}, err
		}
		return RollbackReceipt{
			Generation: status.Generation, MinimumWriterVersion: WriterA,
			CursorIssueVersion: 4, RolledBackAt: now,
		}, nil
	})
}

func (s *Service) RetireV4(ctx context.Context, proof FleetProof) (RetirementReceipt, error) {
	return updateCapability(ctx, s, pgx.TxOptions{}, func(tx pgx.Tx, status Status) (RetirementReceipt, error) {
		if status.V4RetiredAt != nil && status.State == StateReady && status.CursorIssueVersion == 5 {
			return RetirementReceipt{Generation: status.Generation, RetiredAt: *status.V4RetiredAt}, nil
		}
		if err := requireState(status, StateReady, 5); err != nil || status.DecodeV4Until == nil || status.V4RetiredAt != nil {
			return RetirementReceipt{}, ErrInvalidState
		}
		now, err := databaseTime(ctx, tx)
		if err != nil {
			return RetirementReceipt{}, err
		}
		if now.Before(*status.DecodeV4Until) {
			return RetirementReceipt{}, ErrCursorDrainPending
		}
		if err := verifyFleetProof(ctx, tx, proof, WriterB, now); err != nil {
			return RetirementReceipt{}, err
		}
		tag, err := tx.Exec(ctx, `update pgbase_meta.record_membership_capability
				set v4_retired_at = $1, updated_at = $1 where singleton`, now)
		if err := rowsAffectedOne(tag, err, "retire cursor v4"); err != nil {
			return RetirementReceipt{}, err
		}
		return RetirementReceipt{Generation: status.Generation, RetiredAt: now}, nil
	})
}
