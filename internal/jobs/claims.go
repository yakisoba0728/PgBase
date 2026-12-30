package jobs

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// A plain UPDATE can evaluate its time predicate before waiting for a lock.
// Lock the matching generation first, then check expiry against the DB clock.
const lockClaimSQL = `WITH locked_claim AS MATERIALIZED (
 SELECT id,lease_until FROM pgbase_meta.scheduled_jobs
 WHERE id=$1 AND lease_token=$2 AND fence_generation=$3 FOR UPDATE
), live_claim AS (
 SELECT id FROM locked_claim WHERE lease_until>clock_timestamp()
)`

func (s *Service) renewBackupLease(ctx context.Context, claim claimedJob) error {
	result, err := s.pool.Exec(ctx, lockClaimSQL+`
 UPDATE pgbase_meta.scheduled_jobs SET lease_until=clock_timestamp()+make_interval(secs=>$4)
 WHERE id=(SELECT id FROM live_claim)`, claim.ID, claim.token, claim.FenceGeneration, leaseDuration.Seconds())
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return errors.New("managed backup lost its scheduler lease")
	}
	return nil
}

type claimedJob struct {
	Job
	token    uuid.UUID
	timezone string
	runID    int64
}

const claimDueSQL = `WITH due AS (
 SELECT id FROM pgbase_meta.scheduled_jobs
 WHERE enabled AND name=ANY($3::text[]) AND next_run_at<=clock_timestamp()
 AND (lease_until IS NULL OR lease_until<clock_timestamp())
 ORDER BY next_run_at,id FOR UPDATE SKIP LOCKED LIMIT $1
), claimed AS (UPDATE pgbase_meta.scheduled_jobs j SET lease_token=$2,
 lease_until=clock_timestamp()+make_interval(secs=>$4), fence_generation=fence_generation+1,
 last_scheduled_at=CASE WHEN j.attempts=0 OR j.last_scheduled_at IS NULL THEN j.next_run_at ELSE j.last_scheduled_at END,
 attempts=j.attempts+1,last_started_at=clock_timestamp(),updated_at=clock_timestamp()
 FROM due WHERE j.id=due.id
 RETURNING j.id,j.name,j.schedule,j.fence_generation,j.timezone,j.last_scheduled_at,j.attempts,j.last_started_at
), run AS (INSERT INTO pgbase_meta.scheduled_job_runs(job_id,fence_generation,attempt,status,scheduled_at,started_at)
 SELECT id,fence_generation,attempts,'running',last_scheduled_at,last_started_at FROM claimed
 RETURNING id,job_id
) SELECT c.id,c.name,c.schedule,c.fence_generation,c.timezone,c.last_scheduled_at,run.id
 FROM claimed c JOIN run ON run.job_id=c.id`

func (s *Service) claimNamed(ctx context.Context, names []string) ([]claimedJob, error) {
	claims := make([]claimedJob, 0, claimBatch)
	if len(names) == 0 {
		return claims, nil
	}
	err := s.pool.InTx(ctx, pgx.TxOptions{}, func(tx pgx.Tx) error {
		token := uuid.New()
		// The claim writes the history row itself, so every lease that can run
		// a handler has exactly one run row to complete.
		rows, err := tx.Query(ctx, claimDueSQL, claimBatch, token, names, leaseDuration.Seconds())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item claimedJob
			if err := rows.Scan(&item.ID, &item.Name, &item.Schedule, &item.FenceGeneration, &item.timezone, &item.ScheduledAt, &item.runID); err != nil {
				return err
			}
			item.token = token
			claims = append(claims, item)
		}
		return rows.Err()
	})
	return claims, err
}

// Each statement records the run outcome together with the fenced job
// update. Losing the lease still finishes this run row as superseded.
const completeSuccessSQL = lockClaimSQL + `, job AS (UPDATE pgbase_meta.scheduled_jobs SET lease_token=NULL,lease_until=NULL,
 next_run_at=COALESCE($4::timestamptz,clock_timestamp()+make_interval(secs=>$5)),
 last_scheduled_at=$6,attempts=0,last_error=NULL,last_finished_at=clock_timestamp(),updated_at=clock_timestamp()
 WHERE id=(SELECT id FROM live_claim) RETURNING id
) UPDATE pgbase_meta.scheduled_job_runs SET finished_at=clock_timestamp(),
 status=CASE WHEN EXISTS (SELECT 1 FROM job) THEN 'succeeded' ELSE 'superseded' END
 WHERE id=$7 AND job_id=$1 AND status='running'`

const completeFailureSQL = lockClaimSQL + `, job AS (UPDATE pgbase_meta.scheduled_jobs SET lease_token=NULL,lease_until=NULL,
 next_run_at=clock_timestamp()+make_interval(secs=>LEAST(300,power(2,LEAST(attempts,8))::integer)),
 last_error=left($4,$6),last_finished_at=clock_timestamp(),updated_at=clock_timestamp()
 WHERE id=(SELECT id FROM live_claim) RETURNING id
) UPDATE pgbase_meta.scheduled_job_runs SET finished_at=clock_timestamp(),error=left($4,$6),
 status=CASE WHEN EXISTS (SELECT 1 FROM job) THEN 'failed' ELSE 'superseded' END
 WHERE id=$5 AND job_id=$1 AND status='running'`

func (s *Service) complete(ctx context.Context, claim claimedJob, runErr error) error {
	schedule, err := ParseScheduleInLocation(claim.Schedule, claim.timezone)
	if err != nil {
		runErr = errors.Join(runErr, err)
	}
	var next *time.Time
	if runErr == nil && schedule.interval == 0 {
		next, err = s.nextCalendarRun(ctx, schedule, claim.ScheduledAt)
		if err != nil && !errors.Is(err, ErrInvalidSchedule) {
			return err
		}
		runErr = err
	}
	if runErr == nil {
		_, err = s.pool.Exec(ctx, completeSuccessSQL, claim.ID, claim.token, claim.FenceGeneration, next, schedule.interval.Seconds(), claim.ScheduledAt, claim.runID)
	} else {
		// The SQL bounds retries at five minutes, keeps failure text bounded, and
		// fences stale workers that lost a lease while their handler was running.
		_, err = s.pool.Exec(ctx, completeFailureSQL, claim.ID, claim.token, claim.FenceGeneration, jobErrorText(runErr), claim.runID, MaximumRunErrorChars)
	}
	if err != nil {
		return err
	}
	s.pruneRuns(ctx, claim.ID)
	return nil
}

// jobErrorText makes handler error text storable: PostgreSQL text rejects NUL
// and invalid UTF-8, and a rejected completion would leave the lease held and
// the failure unrecorded on every retry.
func jobErrorText(err error) string {
	return strings.ToValidUTF8(strings.ReplaceAll(err.Error(), "\x00", ""), "\uFFFD")
}
