package jobs

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/robfig/cron/v3"
)

// Schedule creates or enables a named durable job. Changing its schedule makes
// an interval job due immediately; a calendar job uses its next occurrence.
// A schedule or timezone change replaces the pending occurrence and its retries.
// An active claim must finish or expire before its configuration can change.
func (s *Service) Schedule(ctx context.Context, name, schedule string) error {
	return s.ScheduleInTimezone(ctx, name, schedule, "UTC")
}

// Match strings.TrimSpace on older rows. PostgreSQL btrim defaults to just
// ASCII space, so supply the Unicode White_Space characters explicitly.
const schedulePadding = " \t\r\n\v\f\u0085\u00a0\u1680" +
	"\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a" +
	"\u2028\u2029\u202f\u205f\u3000"

func (s *Service) ScheduleInTimezone(ctx context.Context, name, schedule, timezone string) error {
	if name == ManagedBackupName {
		return ErrNotManageable
	}
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("schedule job: name is required")
	}
	if err := ValidateExplicitScheduleLocation(schedule, timezone); err != nil {
		return err
	}
	next, err := s.firstRunAt(ctx, schedule, timezone)
	if err != nil {
		return err
	}
	schedule, timezone = strings.TrimSpace(schedule), strings.TrimSpace(timezone)
	const unchanged = `btrim(pgbase_meta.scheduled_jobs.schedule,$6)=excluded.schedule
	 AND btrim(pgbase_meta.scheduled_jobs.timezone,$6)=excluded.timezone`
	return s.editOneJob(ctx, `INSERT INTO pgbase_meta.scheduled_jobs(id,name,schedule,timezone,next_run_at)
	 VALUES($1,$2,$3,$4,COALESCE($5::timestamptz,statement_timestamp())) ON CONFLICT (name) DO UPDATE SET
	 enabled=true,next_run_at=CASE WHEN `+unchanged+` THEN pgbase_meta.scheduled_jobs.next_run_at ELSE excluded.next_run_at END,
	 attempts=CASE WHEN `+unchanged+` THEN pgbase_meta.scheduled_jobs.attempts ELSE 0 END,
	 last_scheduled_at=CASE WHEN `+unchanged+` THEN pgbase_meta.scheduled_jobs.last_scheduled_at ELSE NULL END,
	 last_error=CASE WHEN `+unchanged+` THEN pgbase_meta.scheduled_jobs.last_error ELSE NULL END,
	 schedule=excluded.schedule,timezone=$4,lease_token=NULL,lease_until=NULL,
	 fence_generation=pgbase_meta.scheduled_jobs.fence_generation+1,updated_at=clock_timestamp()
	 WHERE pgbase_meta.scheduled_jobs.lease_until IS NULL OR pgbase_meta.scheduled_jobs.lease_until<clock_timestamp()`, uuid.New(), name, schedule, timezone, next, schedulePadding)
}

// ParseSchedule deliberately supports only @every durations. Durations are
// evaluated from PostgreSQL's UTC clock, have second precision, and are
// bounded to prevent a busy loop or accidental multi-day silent schedule.
func ParseSchedule(schedule string) (time.Duration, error) {
	value, ok := strings.CutPrefix(strings.TrimSpace(schedule), "@every ")
	if !ok {
		return 0, fmt.Errorf("%w: expected @every <duration>", ErrInvalidSchedule)
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration < time.Second || duration > 24*time.Hour || duration%time.Second != 0 {
		return 0, fmt.Errorf("%w: duration must be 1s through 24h at second precision", ErrInvalidSchedule)
	}
	return duration, nil
}

type Schedule struct {
	interval time.Duration
	calendar cron.Schedule
}

// ValidateExplicitScheduleLocation rejects ambiguous locations on new writes.
// ParseScheduleInLocation still reads locations accepted by older versions.
func ValidateExplicitScheduleLocation(value, timezone string) error {
	if strings.TrimSpace(timezone) == "Local" {
		return fmt.Errorf("%w: choose an explicit IANA timezone", ErrInvalidSchedule)
	}
	if hasCronTimezone(strings.TrimSpace(value)) {
		return fmt.Errorf("%w: set the timezone in its own field", ErrInvalidSchedule)
	}
	return nil
}

func hasCronTimezone(value string) bool {
	return strings.HasPrefix(value, "TZ=") || strings.HasPrefix(value, "CRON_TZ=")
}

func ParseScheduleInLocation(value, timezone string) (Schedule, error) {
	timezone = strings.TrimSpace(timezone)
	location, err := time.LoadLocation(timezone)
	if err != nil || timezone == "" {
		return Schedule{}, fmt.Errorf("%w: unknown timezone", ErrInvalidSchedule)
	}
	if interval, err := ParseSchedule(value); err == nil {
		return Schedule{interval: interval}, nil
	}
	value = strings.TrimSpace(value)
	if hasCronTimezone(value) && !strings.ContainsRune(value, ' ') {
		return Schedule{}, fmt.Errorf("%w: a cron timezone prefix must be followed by a schedule", ErrInvalidSchedule)
	}
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	calendar, err := parser.Parse(value)
	if err != nil {
		return Schedule{}, fmt.Errorf("%w: expected @every <duration> or five-field cron", ErrInvalidSchedule)
	}
	if calendar.Next(time.Now().In(location)).IsZero() {
		return Schedule{}, fmt.Errorf("%w: cron has no next occurrence", ErrInvalidSchedule)
	}
	return Schedule{calendar: locationSchedule{location, calendar}}, nil
}

func (s Schedule) Next(after time.Time) time.Time {
	if s.interval > 0 {
		return after.Add(s.interval)
	}
	return s.calendar.Next(after)
}

type locationSchedule struct {
	location *time.Location
	schedule cron.Schedule
}

func (s locationSchedule) Next(after time.Time) time.Time {
	return s.schedule.Next(after.In(s.location))
}

// A nil first run lets the write make an interval job immediately due on the database clock.
func (s *Service) firstRunAt(ctx context.Context, value, timezone string) (*time.Time, error) {
	schedule, err := ParseScheduleInLocation(value, timezone)
	if err != nil || schedule.interval > 0 {
		return nil, err
	}
	return s.nextCalendarRun(ctx, schedule, time.Time{})
}

func (s *Service) nextCalendarRun(ctx context.Context, schedule Schedule, lastOccurrence time.Time) (*time.Time, error) {
	var now time.Time
	if err := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return nil, err
	}
	if lastOccurrence.After(now) {
		now = lastOccurrence
	}
	next := schedule.Next(now)
	if next.IsZero() {
		return nil, fmt.Errorf("%w: cron has no next occurrence", ErrInvalidSchedule)
	}
	return &next, nil
}
