package metrics

import (
	"regexp"
	"strings"
	"testing"
)

func TestRenderIncludesCountersAndBuildInfo(t *testing.T) {
	registry := New("v0.4.0", "abc1234")
	done := registry.Begin()
	done("GET", "/api/v1/products", 200)
	doneSecond := registry.Begin()
	doneSecond("POST", "/api/v1/redeem", 500)

	output := registry.Render()
	for _, want := range []string{
		`nover_http_requests_total{method="GET",route="/api/v1/products",status="200"} 1`,
		`nover_http_requests_total{method="POST",route="/api/v1/redeem",status="500"} 1`,
		`nover_http_requests_in_flight 0`,
		`nover_build_info{version="v0.4.0",commit="abc1234"} 1`,
		"# TYPE nover_http_requests_total counter",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("Render() missing %q:\n%s", want, output)
		}
	}
}

func TestRenderOperationalRendersStatusGaugesSortedAndEscaped(t *testing.T) {
	snapshot := OperationalSnapshot{
		WebhookDeliveries:    map[string]int64{"PENDING": 4, "DELIVERED": 12, "DEAD": 0, `we"ird`: 2},
		AuditExports:         map[string]int64{"RUNNING": 1, "DONE": 9},
		EntitlementsActive:   42,
		RedeemCodesAvailable: 7,
	}
	output := RenderOperational(snapshot, true)
	for _, want := range []string{
		"nover_operational_metrics_ok 1",
		"# TYPE nover_webhook_deliveries gauge",
		`nover_webhook_deliveries{status="PENDING"} 4`,
		`nover_webhook_deliveries{status="DELIVERED"} 12`,
		`nover_webhook_deliveries{status="DEAD"} 0`,
		`nover_webhook_deliveries{status="we\"ird"} 2`,
		"# TYPE nover_audit_exports gauge",
		`nover_audit_exports{status="DONE"} 9`,
		`nover_audit_exports{status="RUNNING"} 1`,
		"nover_entitlements_active 42",
		"nover_redeem_codes_available 7",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("RenderOperational() missing %q:\n%s", want, output)
		}
	}
	// Statuses are sorted inside each gauge so consecutive scrapes are diffable.
	if strings.Index(output, `status="DELIVERED"`) > strings.Index(output, `status="PENDING"`) {
		t.Fatalf("webhook statuses are not sorted:\n%s", output)
	}
	// Labels never carry a tenant dimension (the rollup is all tenants).
	if strings.Contains(output, `tenant="`) || strings.Contains(output, `tenant_id=`) {
		t.Fatalf("operational gauges must not expose a tenant label:\n%s", output)
	}
}

func TestRenderOperationalHandlesEmptySnapshot(t *testing.T) {
	output := RenderOperational(OperationalSnapshot{}, true)
	for _, want := range []string{
		"nover_operational_metrics_ok 1",
		"# HELP nover_webhook_deliveries",
		"# TYPE nover_webhook_deliveries gauge",
		"# TYPE nover_audit_exports gauge",
		"nover_entitlements_active 0",
		"nover_redeem_codes_available 0",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("RenderOperational() missing %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, "{status=") {
		t.Fatalf("empty snapshot must not emit status samples:\n%s", output)
	}
}

func TestRenderOperationalFailureEmitsOnlyMarker(t *testing.T) {
	snapshot := OperationalSnapshot{
		WebhookDeliveries:    map[string]int64{"PENDING": 3},
		EntitlementsActive:   99,
		RedeemCodesAvailable: 5,
	}
	output := RenderOperational(snapshot, false)
	if !strings.Contains(output, "nover_operational_metrics_ok 0") {
		t.Fatalf("RenderOperational(false) missing failure marker:\n%s", output)
	}
	for _, unwanted := range []string{
		"nover_webhook_deliveries", "nover_audit_exports", "nover_entitlements_active",
		"nover_redeem_codes_available", "nover_storage_used_bytes", "nover_storage_usage_ratio",
		"nover_storage_over_soft_limit",
	} {
		if strings.Contains(output, unwanted) {
			t.Fatalf("failed snapshot must not emit %q:\n%s", unwanted, output)
		}
	}
}

// TestRenderWithOperationalAppendsAfterHTTPMetrics keeps the original output
// intact: the operational block is appended, never substituted.
func TestRenderWithOperationalAppendsAfterHTTPMetrics(t *testing.T) {
	registry := New("dev", "unknown")
	output := registry.Render() + RenderOperational(OperationalSnapshot{RedeemCodesAvailable: 1}, true)
	httpIndex := strings.Index(output, "nover_build_info{")
	operationalIndex := strings.Index(output, "nover_operational_metrics_ok")
	if httpIndex < 0 || operationalIndex < 0 || operationalIndex < httpIndex {
		t.Fatalf("operational block is not appended after the HTTP metrics:\n%s", output)
	}
}

func TestRenderBoundsLabels(t *testing.T) {
	registry := New("dev", "unknown")
	done := registry.Begin()
	done("GET", "/api/v1/"+strings.Repeat("x", 400), 404)
	output := registry.Render()
	if len(output) > 2000 {
		t.Fatalf("Render() output unexpectedly large: %d bytes", len(output))
	}
	if strings.Contains(output, strings.Repeat("x", 300)) {
		t.Fatal("Render() did not bound the route label")
	}
}

// sampleLine matches the text exposition grammar: metric name, an optional
// single-label block with escaped double-quoted values, then a number.
var sampleLine = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*(\{[a-zA-Z_][a-zA-Z0-9_]*="([^"\\]|\\.)*"(,[a-zA-Z_][a-zA-Z0-9_]*="([^"\\]|\\.)*")*\})? -?[0-9]+(\.[0-9]+)?$`)

// TestExpositionIsValidPrometheusText keeps the whole response parseable: every
// non-comment, non-blank line must be a legal sample, including escaped labels
// and the operational block appended after the HTTP metrics.
func TestExpositionIsValidPrometheusText(t *testing.T) {
	registry := New("v0.10.1", "abc1234")
	done := registry.Begin()
	done("GET", "/api/v1/products", 200)
	output := registry.Render() + RenderOperational(OperationalSnapshot{
		WebhookDeliveries:    map[string]int64{"PENDING": 2, `qu"ote`: 1},
		AuditExports:         map[string]int64{"DONE": 3},
		EntitlementsActive:   5,
		RedeemCodesAvailable: 0,
	}, true)
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !sampleLine.MatchString(line) {
			t.Fatalf("invalid exposition line %q in:\n%s", line, output)
		}
	}
}
