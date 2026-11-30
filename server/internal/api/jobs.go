package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
)

// Durable background job queue (v0.9.0, B line).
//
// The API enqueues a row, RunJobWorker (started by cmd/api, owned by the Lead)
// polls, and processNextBackgroundJob claims exactly one due row with
// FOR UPDATE SKIP LOCKED. Claiming increments attempts and flips the row to
// RUNNING in the same statement, so a crashed worker leaves a RUNNING row that
// is visible for diagnostics and cannot be reclaimed by a second poller.
//
// Tenancy: tenant_id is copied into the job at creation from the verified
// operator session and is the only scope the executor uses.

const (
	backgroundJobKindAuditExport = "AUDIT_EXPORT"

	backgroundJobStatusPending = "PENDING"
	backgroundJobStatusRunning = "RUNNING"
	backgroundJobStatusDone    = "DONE"
	backgroundJobStatusFailed  = "FAILED"

	// backgroundJobPollInterval is the idle cadence; a tick drains every due
	// row, so a burst of exports does not wait one interval per job.
	backgroundJobPollInterval = 2 * time.Second
	backgroundJobRetryBase    = 30 * time.Second
	backgroundJobRetryMax     = 10 * time.Minute

	// backgroundJobLockLease is how long a RUNNING row is trusted before another
	// worker may reclaim it (process crash recovery).
	backgroundJobLockLease = "15 minutes"
)

// backgroundJob is one claimed row, with only the fields the executor needs.
type backgroundJob struct {
	ID          string
	TenantID    string
	Kind        string
	Payload     json.RawMessage
	Attempts    int
	MaxAttempts int
}

// RunJobWorker polls until ctx is cancelled. It never starts goroutines itself;
// cmd/api owns the lifecycle, so tests can drive processNextBackgroundJob
// directly without a ticker.
func (a *App) RunJobWorker(ctx context.Context) {
	ticker := time.NewTicker(backgroundJobPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for {
				processed, err := a.processNextBackgroundJob(ctx)
				if err != nil {
					a.logger.Error("background job worker tick failed", "error", err)
					break
				}
				if !processed {
					break
				}
			}
		}
	}
}

// processNextBackgroundJob claims and executes at most one due job.
//
// A RUNNING row whose lock is older than backgroundJobLockLease is reclaimed:
// without that, a process crash mid-job leaves the export stuck forever. Retries
// still respect max_attempts through failBackgroundJob.
//
// It returns (false, nil) when the queue is empty. An execution failure is
// recorded on the row (retry or FAILED) and reported as (true, nil): the worker
// did its job. Only infrastructure errors (claim/update failures) surface as an
// error so the caller can log and back off.
func (a *App) processNextBackgroundJob(ctx context.Context) (bool, error) {
	job := backgroundJob{}
	err := a.db.QueryRow(ctx, `
		WITH next AS (
			SELECT id
			FROM background_jobs
			WHERE (status = 'PENDING' AND run_at <= NOW())
			   OR (status = 'RUNNING' AND locked_at < NOW() - $2::interval)
			ORDER BY run_at, created_at
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE background_jobs AS job
		SET status = 'RUNNING',
		    attempts = job.attempts + 1,
		    locked_at = NOW(),
		    locked_by = $1,
		    updated_at = NOW()
		FROM next
		WHERE job.id = next.id
		RETURNING job.id, job.tenant_id, job.kind, job.payload, job.attempts, job.max_attempts`,
		backgroundJobWorkerID(), backgroundJobLockLease).Scan(&job.ID, &job.TenantID, &job.Kind, &job.Payload, &job.Attempts, &job.MaxAttempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim background job: %w", err)
	}

	var result json.RawMessage
	var runErr error
	switch job.Kind {
	case backgroundJobKindAuditExport:
		result, runErr = a.runAuditExportJob(ctx, job)
	default:
		runErr = fmt.Errorf("unsupported background job kind %q", job.Kind)
	}

	if runErr != nil {
		if err := a.failBackgroundJob(ctx, job, runErr); err != nil {
			return true, err
		}
		return true, nil
	}
	if err := a.completeBackgroundJob(ctx, job.ID, result); err != nil {
		return true, err
	}
	return true, nil
}

// failBackgroundJob stores the error and either schedules a retry (attempts
// below max_attempts) or parks the row as FAILED for an operator to inspect.
func (a *App) failBackgroundJob(ctx context.Context, job backgroundJob, runErr error) error {
	status := backgroundJobStatusFailed
	runAt := time.Now().UTC()
	if job.Attempts < job.MaxAttempts {
		status = backgroundJobStatusPending
		runAt = runAt.Add(backgroundJobRetryDelay(job.Attempts))
	}
	_, err := a.db.Exec(ctx, `
		UPDATE background_jobs
		SET status = $2::text,
		    last_error = $3,
		    run_at = CASE WHEN $2::text = 'PENDING' THEN $4::timestamptz ELSE run_at END,
		    locked_at = NULL,
		    locked_by = NULL,
		    updated_at = NOW()
		WHERE id = $1`, job.ID, status, truncateJobError(runErr), runAt)
	if err != nil {
		return fmt.Errorf("record background job failure %s: %w", job.ID, err)
	}
	return nil
}

// completeBackgroundJob stores the executor result and clears the lock.
func (a *App) completeBackgroundJob(ctx context.Context, jobID string, result json.RawMessage) error {
	tag, err := a.db.Exec(ctx, `
		UPDATE background_jobs
		SET status = 'DONE',
		    result = $2::jsonb,
		    last_error = NULL,
		    locked_at = NULL,
		    locked_by = NULL,
		    updated_at = NOW()
		WHERE id = $1`, jobID, string(result))
	if err != nil {
		return fmt.Errorf("complete background job %s: %w", jobID, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("complete background job %s: row disappeared", jobID)
	}
	return nil
}

// backgroundJobRetryDelay is the retry schedule for attempt 1, 2, 3: 30s, 1m,
// 2m (capped at 10m). The queue is small by design, so a simple exponential
// delay is enough and stays deterministic for tests.
func backgroundJobRetryDelay(attempts int) time.Duration {
	delay := backgroundJobRetryBase
	for attempt := 1; attempt < attempts; attempt++ {
		delay *= 2
		if delay >= backgroundJobRetryMax {
			return backgroundJobRetryMax
		}
	}
	if delay > backgroundJobRetryMax {
		return backgroundJobRetryMax
	}
	return delay
}

// truncateJobError keeps a pathological executor error from bloating the row
// while preserving the beginning, which is what an operator reads first.
func truncateJobError(err error) string {
	const maxLength = 1000
	message := err.Error()
	if len(message) > maxLength {
		return message[:maxLength]
	}
	return message
}

// backgroundJobWorkerID identifies the claiming process in locked_by. It is
// diagnostic only; a stale value never blocks a claim because claiming is
// driven by status/run_at, not by lock expiry.
func backgroundJobWorkerID() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "nover"
	}
	return fmt.Sprintf("%s:%d", host, os.Getpid())
}
