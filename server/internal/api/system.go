package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"time"

	"github.com/YtMour/NOVER/server/internal/buildinfo"
	"github.com/YtMour/NOVER/server/internal/db"
	metricspkg "github.com/YtMour/NOVER/server/internal/metrics"
)

// storageStatusTimeout bounds the storage aggregate behind /system/status so the
// deployment page answers even while the file tables are being scanned.
const storageStatusTimeout = 2 * time.Second

// errStorageUsageUnavailable is returned when the API has no database pool to
// aggregate storage bytes from (unit tests, or a boot that failed before wiring).
var errStorageUsageUnavailable = errors.New("storage usage needs a database pool")

// systemStatus is an operator-facing summary used by the console deployment
// page to verify upgrades, migrations, database latency and storage health.
func (a *App) systemStatus(w http.ResponseWriter, r *http.Request) {
	dbReady := true
	latencyStart := time.Now()
	if err := a.db.Ping(r.Context()); err != nil {
		dbReady = false
	}
	latency := time.Since(latencyStart)

	plan, planErr := db.Plan(r.Context(), a.db)
	if planErr != nil {
		a.logError(r, "load migration plan failed", planErr)
	}
	storageWritable := false
	storagePath := a.cfg.StorageDir
	if storagePath != "" {
		if file, err := os.CreateTemp(storagePath, ".status-*"); err == nil {
			name := file.Name()
			_ = file.Close()
			_ = os.Remove(name)
			storageWritable = true
		}
	}

	// The storage aggregate degrades on its own: a failing SUM must not turn the
	// whole deployment page into an error, so the bytes fall back to 0 and the
	// response carries a storage_error marker beside them.
	assetBytes, attachmentBytes, storageErr := a.storageUsageTotals(r.Context())
	storage := storageStatus(storagePath, storageWritable, assetBytes, attachmentBytes, a.cfg.StorageSoftLimitBytes)
	if storageErr != nil {
		a.logError(r, "storage usage aggregate failed", storageErr)
		storage["storage_error"] = "storage usage could not be read"
	}

	payload := map[string]any{
		"app": map[string]any{
			"name":           "nover",
			"version":        buildinfo.Version,
			"commit":         buildinfo.Commit,
			"built_at":       buildinfo.BuiltAt,
			"environment":    a.cfg.Environment,
			"uptime_seconds": int64(time.Since(a.startedAt).Seconds()),
		},
		"database": map[string]any{
			"ready":      dbReady,
			"latency_ms": float64(latency.Microseconds()) / 1000.0,
			"migrations": map[string]any{
				"applied": plan.Applied,
				"pending": plan.Pending,
				"latest":  plan.Latest,
			},
			"schema_ready": plan.SchemaReady,
		},
		"storage": storage,
	}
	if planErr != nil {
		payload["migrations_error"] = "migration status could not be read"
	}
	writeJSON(w, http.StatusOK, payload)
}

// storageStatus builds the storage block of /system/status. It is pure so the
// response shape and the ratio arithmetic are testable without a database.
//
// used_bytes spans every tenant and both private-volume tables (delivery assets
// plus support-ticket attachments). Audit export artifacts are deliberately
// excluded: they are transient background-job output that the maintenance
// command prunes, so they are not part of the volume an operator sizes. The soft
// limit is observation only -- an over-limit state never blocks an upload.
func storageStatus(path string, writable bool, assetBytes, attachmentBytes, softLimitBytes int64) map[string]any {
	usedBytes := assetBytes + attachmentBytes
	return map[string]any{
		"path":             path,
		"writable":         writable,
		"used_bytes":       usedBytes,
		"asset_bytes":      assetBytes,
		"attachment_bytes": attachmentBytes,
		"soft_limit_bytes": softLimitBytes,
		"usage_ratio":      metricspkg.StorageUsageRatio(usedBytes, softLimitBytes),
		"over_soft_limit":  metricspkg.StorageOverSoftLimit(usedBytes, softLimitBytes),
	}
}

// storageUsageTotals sums the two private-volume file tables across every
// tenant. SUM over BIGINT is NUMERIC in PostgreSQL, so both sums are cast back
// to BIGINT to keep the scan into int64 exact.
func (a *App) storageUsageTotals(ctx context.Context) (assetBytes, attachmentBytes int64, err error) {
	if a.db == nil {
		return 0, 0, errStorageUsageUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, storageStatusTimeout)
	defer cancel()
	assetBytes, err = a.countScalar(ctx, `SELECT COALESCE(SUM(size_bytes), 0)::BIGINT FROM assets`)
	if err != nil {
		return 0, 0, err
	}
	attachmentBytes, err = a.countScalar(ctx, `SELECT COALESCE(SUM(size_bytes), 0)::BIGINT FROM support_ticket_attachments`)
	if err != nil {
		return 0, 0, err
	}
	return assetBytes, attachmentBytes, nil
}
