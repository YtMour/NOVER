package api

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/YtMour/NOVER/server/internal/config"
)

// TestApplyStorageHealthShape locks the storage fields of /ops/health: the byte
// split, the derived total, the 0-1 ratio and the over-limit flag must agree
// with the aggregate SQL reused from /system/status (COALESCE(SUM(size_bytes),0)
// over assets and support_ticket_attachments). The soft limit is observation
// only, so no field ever reports enforcement.
func TestApplyStorageHealthShape(t *testing.T) {
	tests := []struct {
		name              string
		assetBytes        int64
		attachmentBytes   int64
		softLimitBytes    int64
		usageErr          error
		wantUsed          int64
		wantSoftLimit     int64
		wantRatio         float64
		wantOverSoftLimit bool
		wantError         bool
	}{
		{
			name:            "no soft limit configured keeps the ratio at zero",
			assetBytes:      800,
			attachmentBytes: 200,
			softLimitBytes:  0,
			wantUsed:        1000,
			wantSoftLimit:   0,
			wantRatio:       0,
		},
		{
			name:            "usage under the soft limit reports the exact fraction",
			assetBytes:      750,
			attachmentBytes: 250,
			softLimitBytes:  4000,
			wantUsed:        1000,
			wantSoftLimit:   4000,
			wantRatio:       0.25,
		},
		{
			name:              "usage over the soft limit caps the ratio and flags it",
			assetBytes:        900,
			attachmentBytes:   600,
			softLimitBytes:    1000,
			wantUsed:          1500,
			wantSoftLimit:     1000,
			wantRatio:         1,
			wantOverSoftLimit: true,
		},
		{
			name:           "empty volume stays zero with a configured limit",
			softLimitBytes: 1000,
			wantSoftLimit:  1000,
			wantRatio:      0,
		},
		{
			name:              "unreadable aggregate zeroes the bytes and flags the gap",
			assetBytes:        900,
			attachmentBytes:   600,
			softLimitBytes:    1000,
			usageErr:          errors.New("aggregate failed"),
			wantUsed:          0,
			wantSoftLimit:     1000,
			wantRatio:         0,
			wantOverSoftLimit: false,
			wantError:         true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			view := opsHealthView{}
			applyStorageHealth(&view, test.assetBytes, test.attachmentBytes, test.softLimitBytes, test.usageErr)
			if view.StorageUsedBytes != test.wantUsed {
				t.Fatalf("storage_used_bytes = %d, want %d", view.StorageUsedBytes, test.wantUsed)
			}
			if view.StorageSoftLimitBytes != test.wantSoftLimit {
				t.Fatalf("storage_soft_limit_bytes = %d, want %d", view.StorageSoftLimitBytes, test.wantSoftLimit)
			}
			if view.StorageUsageRatio != test.wantRatio {
				t.Fatalf("storage_usage_ratio = %v, want %v", view.StorageUsageRatio, test.wantRatio)
			}
			if view.StorageOverSoftLimit != test.wantOverSoftLimit {
				t.Fatalf("storage_over_soft_limit = %v, want %v", view.StorageOverSoftLimit, test.wantOverSoftLimit)
			}
			if view.StorageError != test.wantError {
				t.Fatalf("storage_error = %v, want %v", view.StorageError, test.wantError)
			}
			if view.StorageUsageRatio < 0 || view.StorageUsageRatio > 1 {
				t.Fatalf("storage_usage_ratio = %v, want a 0-1 fraction", view.StorageUsageRatio)
			}
		})
	}
}

// TestOpsHealthViewJSONShape pins the wire contract the console zod schema
// parses: the eight v0.10.0 counters keep their names and the storage block adds
// exactly five fields, so an older console keeps working (it ignores them).
func TestOpsHealthViewJSONShape(t *testing.T) {
	view := opsHealthView{
		GeneratedAt:      time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		FailedWebhooks:   1,
		DeadWebhooks:     2,
		PendingWebhooks:  3,
		FailedExports:    4,
		ActiveExports:    5,
		OpenTickets:      6,
		OverdueTickets:   7,
		UnrespondedFirst: 8,
	}
	applyStorageHealth(&view, 900, 600, 1000, nil)

	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal ops health view: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(encoded, &payload); err != nil {
		t.Fatalf("decode ops health view: %v", err)
	}

	for name, want := range map[string]float64{
		"failed_webhooks":          1,
		"dead_webhooks":            2,
		"pending_webhooks":         3,
		"failed_exports":           4,
		"active_exports":           5,
		"open_tickets":             6,
		"overdue_tickets":          7,
		"unresponded_first":        8,
		"storage_used_bytes":       1500,
		"storage_soft_limit_bytes": 1000,
		"storage_usage_ratio":      1,
	} {
		got, ok := payload[name].(float64)
		if !ok {
			t.Fatalf("%s is missing from the payload: %v", name, payload)
		}
		if got != want {
			t.Fatalf("%s = %v, want %v", name, got, want)
		}
	}
	if got, ok := payload["storage_over_soft_limit"].(bool); !ok || !got {
		t.Fatalf("storage_over_soft_limit = %v, want true", payload["storage_over_soft_limit"])
	}
	if got, ok := payload["storage_error"].(bool); !ok || got {
		t.Fatalf("storage_error = %v, want false on a successful aggregate", payload["storage_error"])
	}
	if _, ok := payload["generated_at"].(string); !ok {
		t.Fatalf("generated_at is missing from the payload: %v", payload)
	}
	if len(payload) != 14 {
		t.Fatalf("payload keys = %d, want 14: %v", len(payload), payload)
	}
}

// TestOpsHealthStorageFailureKeepsCounters is the degradation contract for
// /ops/health without a database: when the storage aggregate fails (a half-built
// App has no pool) the handler marks storage_error instead of failing, and the
// already-loaded counters stay exactly as they were.
func TestOpsHealthStorageFailureKeepsCounters(t *testing.T) {
	app := &App{cfg: config.Config{StorageSoftLimitBytes: 4096}}
	view := opsHealthView{
		GeneratedAt:      time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		FailedWebhooks:   1,
		DeadWebhooks:     2,
		PendingWebhooks:  3,
		FailedExports:    4,
		ActiveExports:    5,
		OpenTickets:      6,
		OverdueTickets:   7,
		UnrespondedFirst: 8,
	}
	before := view

	assetBytes, attachmentBytes, storageErr := app.storageUsageTotals(t.Context())
	if storageErr == nil {
		t.Fatal("storageUsageTotals() error = nil, want a pool error on a half-built App")
	}
	applyStorageHealth(&view, assetBytes, attachmentBytes, app.cfg.StorageSoftLimitBytes, storageErr)

	if !view.StorageError {
		t.Fatal("storage_error = false, want true when the aggregate fails")
	}
	if view.StorageUsedBytes != 0 || view.StorageUsageRatio != 0 || view.StorageOverSoftLimit {
		t.Fatalf("failed aggregate must report zeros, got %#v", view)
	}
	if view.StorageSoftLimitBytes != 4096 {
		t.Fatalf("storage_soft_limit_bytes = %d, want the configured 4096", view.StorageSoftLimitBytes)
	}
	if view.GeneratedAt != before.GeneratedAt ||
		view.FailedWebhooks != before.FailedWebhooks ||
		view.DeadWebhooks != before.DeadWebhooks ||
		view.PendingWebhooks != before.PendingWebhooks ||
		view.FailedExports != before.FailedExports ||
		view.ActiveExports != before.ActiveExports ||
		view.OpenTickets != before.OpenTickets ||
		view.OverdueTickets != before.OverdueTickets ||
		view.UnrespondedFirst != before.UnrespondedFirst {
		t.Fatalf("storage failure changed the counters: got %#v, want %#v", view, before)
	}
}
