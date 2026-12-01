package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	metricspkg "github.com/YtMour/NOVER/server/internal/metrics"
)

// TestMetricsHandlerKeepsHTTPMetricsWhenSnapshotFails covers the "DB is down"
// contract: the handler still answers 200 with the in-process HTTP metrics and
// flags the missing operational gauges with nover_operational_metrics_ok 0.
func TestMetricsHandlerKeepsHTTPMetricsWhenSnapshotFails(t *testing.T) {
	app := &App{
		metrics: metricspkg.New("v0.10.1", "deadbee"),
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	done := app.metrics.Begin()
	done("GET", "/healthz", http.StatusOK)

	recorder := httptest.NewRecorder()
	app.metricsHandler(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if got := recorder.Header().Get("Content-Type"); got != "text/plain; version=0.0.4; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
	body := recorder.Body.String()
	for _, want := range []string{
		`nover_http_requests_total{method="GET",route="/healthz",status="200"} 1`,
		`nover_build_info{version="v0.10.1",commit="deadbee"} 1`,
		"# TYPE nover_operational_metrics_ok gauge",
		"nover_operational_metrics_ok 0",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics body missing %q:\n%s", want, body)
		}
	}
	// A failed snapshot must not invent counts.
	for _, unwanted := range []string{"nover_webhook_deliveries", "nover_entitlements_active", "nover_operational_metrics_ok 1"} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("failed snapshot emitted %q:\n%s", unwanted, body)
		}
	}
}

// TestMetricsHandlerToleratesNilLoggerAndRegistry proves the handler cannot
// panic on a half-built App (no logger, no registry): it degrades to the failure
// marker instead.
func TestMetricsHandlerToleratesNilLoggerAndRegistry(t *testing.T) {
	recorder := httptest.NewRecorder()
	(&App{}).metricsHandler(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if body := recorder.Body.String(); !strings.Contains(body, "nover_operational_metrics_ok 0") {
		t.Fatalf("metrics body missing failure marker:\n%s", body)
	}
}

func TestOperationalSnapshotRequiresDatabase(t *testing.T) {
	if _, err := (&App{}).operationalSnapshot(t.Context()); err == nil {
		t.Fatal("operationalSnapshot() error = nil, want a pool error")
	}
}

func TestSeedStatusDefaults(t *testing.T) {
	tests := []struct {
		name     string
		known    []string
		observed map[string]int64
		want     map[string]int64
	}{
		{
			name:     "empty observation keeps every known status at zero",
			known:    []string{"PENDING", "DELIVERED"},
			observed: nil,
			want:     map[string]int64{"PENDING": 0, "DELIVERED": 0},
		},
		{
			name:     "observed counts override the zero seed",
			known:    []string{"PENDING", "DELIVERED", "FAILED", "DEAD"},
			observed: map[string]int64{"DELIVERED": 7, "DEAD": 2},
			want:     map[string]int64{"PENDING": 0, "DELIVERED": 7, "FAILED": 0, "DEAD": 2},
		},
		{
			name:     "unknown status from the database is preserved",
			known:    []string{"PENDING"},
			observed: map[string]int64{"PENDING": 1, "RETRYING": 4},
			want:     map[string]int64{"PENDING": 1, "RETRYING": 4},
		},
		{
			name:     "zero observation for a known status stays a single series",
			known:    []string{"RUNNING"},
			observed: map[string]int64{"RUNNING": 0},
			want:     map[string]int64{"RUNNING": 0},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := seedStatusDefaults(test.known, test.observed)
			if len(got) != len(test.want) {
				t.Fatalf("len(got) = %d (%v), want %d (%v)", len(got), got, len(test.want), test.want)
			}
			for status, want := range test.want {
				if got[status] != want {
					t.Fatalf("counts[%q] = %d, want %d (all: %v)", status, got[status], want, got)
				}
			}
		})
	}
}

// TestSeedStatusDefaultsDoesNotMutateInput guards the read-only contract: the
// observed map comes straight from the query loop.
func TestSeedStatusDefaultsDoesNotMutateInput(t *testing.T) {
	observed := map[string]int64{"PENDING": 3}
	seedStatusDefaults([]string{"PENDING", "DELIVERED"}, observed)
	if len(observed) != 1 || observed["PENDING"] != 3 {
		t.Fatalf("input mutated: %v", observed)
	}
}

// TestMetricStatusSetsMatchSchemaEnums locks the label values to the checked
// statuses of webhook_deliveries (0011_outbound_webhooks.sql) and
// background_jobs (0012_background_jobs.sql). A new status in a future migration
// must update these lists, otherwise its series silently disappears.
func TestMetricStatusSetsMatchSchemaEnums(t *testing.T) {
	tests := []struct {
		name string
		got  []string
		want []string
	}{
		{
			name: "webhook_deliveries.status",
			got:  webhookDeliveryStatuses,
			want: []string{"DEAD", "DELIVERED", "FAILED", "PENDING"},
		},
		{
			name: "background_jobs.status",
			got:  auditExportStatuses,
			want: []string{"DONE", "FAILED", "PENDING", "RUNNING"},
		},
	}
	for _, test := range tests {
		sorted := append([]string(nil), test.got...)
		sort.Strings(sorted)
		if strings.Join(sorted, ",") != strings.Join(test.want, ",") {
			t.Fatalf("%s statuses = %v, want %v", test.name, sorted, test.want)
		}
	}
}
