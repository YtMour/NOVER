package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/YtMour/NOVER/server/internal/config"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestStorageStatusShape locks the /system/status storage block: the byte split,
// the derived total, the ratio and the over-limit flag must all agree with the
// SQL the handler runs (COALESCE(SUM(size_bytes), 0) over assets and
// support_ticket_attachments).
func TestStorageStatusShape(t *testing.T) {
	tests := []struct {
		name              string
		assetBytes        int64
		attachmentBytes   int64
		softLimitBytes    int64
		wantUsed          int64
		wantRatio         float64
		wantOverSoftLimit bool
	}{
		{
			name:            "no soft limit configured keeps the ratio at zero",
			assetBytes:      800,
			attachmentBytes: 200,
			softLimitBytes:  0,
			wantUsed:        1000,
			wantRatio:       0,
		},
		{
			name:            "usage under the soft limit reports the exact fraction",
			assetBytes:      750,
			attachmentBytes: 250,
			softLimitBytes:  4000,
			wantUsed:        1000,
			wantRatio:       0.25,
		},
		{
			name:              "usage over the soft limit caps the ratio and flags it",
			assetBytes:        900,
			attachmentBytes:   600,
			softLimitBytes:    1000,
			wantUsed:          1500,
			wantRatio:         1,
			wantOverSoftLimit: true,
		},
		{
			name:           "empty volume stays zero with a configured limit",
			softLimitBytes: 1000,
			wantRatio:      0,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			storage := storageStatus("/srv/nover/files", true, test.assetBytes, test.attachmentBytes, test.softLimitBytes)
			if got := storage["path"]; got != "/srv/nover/files" {
				t.Fatalf("path = %v", got)
			}
			if got := storage["writable"]; got != true {
				t.Fatalf("writable = %v", got)
			}
			if got := storage["asset_bytes"]; got != test.assetBytes {
				t.Fatalf("asset_bytes = %v, want %d", got, test.assetBytes)
			}
			if got := storage["attachment_bytes"]; got != test.attachmentBytes {
				t.Fatalf("attachment_bytes = %v, want %d", got, test.attachmentBytes)
			}
			if got := storage["used_bytes"]; got != test.wantUsed {
				t.Fatalf("used_bytes = %v, want %d", got, test.wantUsed)
			}
			if got := storage["soft_limit_bytes"]; got != test.softLimitBytes {
				t.Fatalf("soft_limit_bytes = %v, want %d", got, test.softLimitBytes)
			}
			if got := storage["usage_ratio"]; got != test.wantRatio {
				t.Fatalf("usage_ratio = %v, want %v", got, test.wantRatio)
			}
			if got := storage["over_soft_limit"]; got != test.wantOverSoftLimit {
				t.Fatalf("over_soft_limit = %v, want %v", got, test.wantOverSoftLimit)
			}
			// The soft limit is observation only: the block never gains an
			// enforcement field, and an unreadable aggregate is the only way an
			// extra key appears (added by the handler, not here).
			if _, ok := storage["storage_error"]; ok {
				t.Fatalf("storageStatus() must not invent storage_error: %v", storage)
			}
			if len(storage) != 8 {
				t.Fatalf("storage block keys = %d, want 8: %v", len(storage), storage)
			}
		})
	}
}

// TestSystemStatusKeepsStorageShapeWhenAggregateFails covers the degradation
// contract on an App whose pool cannot reach PostgreSQL: the handler still
// answers 200, the byte fields fall back to zero, storage_error marks the gap,
// and the rest of the payload keeps its shape.
func TestSystemStatusKeepsStorageShapeWhenAggregateFails(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), "postgres://nover:secret@127.0.0.1:1/nover?connect_timeout=1")
	if err != nil {
		t.Fatalf("build unreachable pool: %v", err)
	}
	t.Cleanup(pool.Close)
	app := &App{
		db:        pool,
		cfg:       config.Config{StorageDir: t.TempDir(), Environment: "development", StorageSoftLimitBytes: 4096},
		logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		startedAt: time.Now(),
	}
	recorder := httptest.NewRecorder()
	app.systemStatus(recorder, httptest.NewRequest(http.MethodGet, "/system/status", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	var payload struct {
		Database struct {
			Ready bool `json:"ready"`
		} `json:"database"`
		Storage struct {
			Path            string  `json:"path"`
			Writable        bool    `json:"writable"`
			UsedBytes       int64   `json:"used_bytes"`
			AssetBytes      int64   `json:"asset_bytes"`
			AttachmentBytes int64   `json:"attachment_bytes"`
			SoftLimitBytes  int64   `json:"soft_limit_bytes"`
			UsageRatio      float64 `json:"usage_ratio"`
			OverSoftLimit   bool    `json:"over_soft_limit"`
			StorageError    string  `json:"storage_error"`
		} `json:"storage"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if payload.Database.Ready {
		t.Fatal("database.ready = true against an unreachable database")
	}
	if !payload.Storage.Writable {
		t.Fatal("writable probe must still succeed on an existing STORAGE_DIR")
	}
	if payload.Storage.Path == "" {
		t.Fatal("storage.path is empty")
	}
	for name, got := range map[string]int64{
		"used_bytes":       payload.Storage.UsedBytes,
		"asset_bytes":      payload.Storage.AssetBytes,
		"attachment_bytes": payload.Storage.AttachmentBytes,
	} {
		if got != 0 {
			t.Fatalf("%s = %d, want 0 when the aggregate fails", name, got)
		}
	}
	if payload.Storage.UsageRatio != 0 || payload.Storage.OverSoftLimit {
		t.Fatalf("unreadable usage must not claim a ratio or an over-limit state: %#v", payload.Storage)
	}
	if payload.Storage.SoftLimitBytes != 4096 {
		t.Fatalf("soft_limit_bytes = %d, want the configured 4096", payload.Storage.SoftLimitBytes)
	}
	if payload.Storage.StorageError == "" {
		t.Fatal("storage_error marker missing while the aggregate failed")
	}
}

// TestSystemStatusStorageTotalsRequiresPool keeps the "half-built App" path
// honest: without a pool the aggregate reports an error, so the handler adds
// storage_error instead of panicking.
func TestSystemStatusStorageTotalsRequiresPool(t *testing.T) {
	if _, _, err := (&App{}).storageUsageTotals(t.Context()); err == nil {
		t.Fatal("storageUsageTotals() error = nil, want a pool error")
	}
}

// TestSystemStatusStorageTotalsFailsFastOnUnreachableDatabase proves a dead
// database cannot hang the deployment page: the aggregate returns an error (and
// the handler degrades to zeros plus storage_error) instead of waiting forever.
func TestSystemStatusStorageTotalsFailsFastOnUnreachableDatabase(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), "postgres://nover:secret@127.0.0.1:1/nover?connect_timeout=1")
	if err != nil {
		t.Fatalf("build unreachable pool: %v", err)
	}
	t.Cleanup(pool.Close)
	app := &App{db: pool}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, _, err := app.storageUsageTotals(ctx); err == nil {
		t.Fatal("unreachable database must fail the storage aggregate")
	}
}
