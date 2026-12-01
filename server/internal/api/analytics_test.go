package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/YtMour/NOVER/server/internal/config"
	"github.com/go-chi/chi/v5"
)

// TestParseAnalyticsDays 锁定 /analytics?days= 的参数契约：缺省 30，
// 只接受 7/30/90，其余一律参数错误（由 handler 转成 400 invalid_window_days）。
func TestParseAnalyticsDays(t *testing.T) {
	tests := []struct {
		name    string
		target  string
		want    int
		wantErr bool
	}{
		{name: "missing defaults to 30", target: "/analytics", want: analyticsDefaultDays},
		{name: "empty value defaults to 30", target: "/analytics?days=", want: analyticsDefaultDays},
		{name: "padded 30 is accepted", target: "/analytics?days=%2030%20", want: 30},
		{name: "week window", target: "/analytics?days=7", want: 7},
		{name: "month window", target: "/analytics?days=30", want: 30},
		{name: "quarter window", target: "/analytics?days=90", want: 90},
		{name: "unsupported window", target: "/analytics?days=14", wantErr: true},
		{name: "zero", target: "/analytics?days=0", wantErr: true},
		{name: "negative", target: "/analytics?days=-7", wantErr: true},
		{name: "not a number", target: "/analytics?days=abc", wantErr: true},
		{name: "fractional", target: "/analytics?days=7.5", wantErr: true},
		{name: "trailing garbage", target: "/analytics?days=90days", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest("GET", test.target, nil)
			got, err := parseAnalyticsDays(request)
			if test.wantErr {
				if err == nil {
					t.Fatalf("parseAnalyticsDays(%q) error = nil, want validation error", test.target)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseAnalyticsDays(%q) error = %v", test.target, err)
			}
			if got != test.want {
				t.Fatalf("parseAnalyticsDays(%q) = %d, want %d", test.target, got, test.want)
			}
		})
	}
}

// TestAnalyticsWindowStart 确认窗口包含今天：days=30 从今天往前 29 天开始，
// days=7 从今天往前 6 天开始，并且起点是 UTC 零点（与 SQL 的日期聚合一致）。
func TestAnalyticsWindowStart(t *testing.T) {
	now := time.Date(2026, 12, 1, 21, 4, 41, 0, time.FixedZone("CST", 8*3600))
	tests := []struct {
		days int
		want string
	}{
		{days: 7, want: "2026-11-25T00:00:00Z"},
		{days: 30, want: "2026-11-02T00:00:00Z"},
		{days: 90, want: "2026-09-03T00:00:00Z"},
		{days: 0, want: "2026-12-01T00:00:00Z"},
	}
	for _, test := range tests {
		got := analyticsWindowStart(now, test.days)
		if got.Location() != time.UTC {
			t.Fatalf("analyticsWindowStart(days=%d) location = %v, want UTC", test.days, got.Location())
		}
		if formatted := got.Format(time.RFC3339); formatted != test.want {
			t.Fatalf("analyticsWindowStart(days=%d) = %s, want %s", test.days, formatted, test.want)
		}
	}
}

// TestBuildAnalyticsDailyFillsGaps 确认缺失日期补 0、日期连续升序，
// 且落在窗口外的时间戳不会挤进序列。
func TestBuildAnalyticsDailyFillsGaps(t *testing.T) {
	start := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	redemptions := map[string]int{"2026-11-26": 3, "2026-12-01": 1, "2026-12-05": 9}
	downloads := map[string]int{"2026-11-25": 2, "2026-11-30": 4}
	daily := buildAnalyticsDaily(start, 7, redemptions, downloads)
	if len(daily) != 7 {
		t.Fatalf("len(daily) = %d, want 7", len(daily))
	}
	wantDates := []string{"2026-11-25", "2026-11-26", "2026-11-27", "2026-11-28", "2026-11-29", "2026-11-30", "2026-12-01"}
	wantRedemptions := []int{0, 3, 0, 0, 0, 0, 1}
	wantDownloads := []int{2, 0, 0, 0, 0, 4, 0}
	for index, point := range daily {
		if point.Date != wantDates[index] {
			t.Fatalf("daily[%d].date = %q, want %q", index, point.Date, wantDates[index])
		}
		if point.Redemptions != wantRedemptions[index] {
			t.Fatalf("daily[%d].redemptions = %d, want %d", index, point.Redemptions, wantRedemptions[index])
		}
		if point.Downloads != wantDownloads[index] {
			t.Fatalf("daily[%d].downloads = %d, want %d", index, point.Downloads, wantDownloads[index])
		}
	}
}

// TestBuildAnalyticsDailyBounds 确认 daily 长度受 90 天上限约束，并且
// 空窗口返回非 nil 切片（JSON 里是 []，不是 null）。
func TestBuildAnalyticsDailyBounds(t *testing.T) {
	start := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	if got := len(buildAnalyticsDaily(start, analyticsMaxDays+10, nil, nil)); got != analyticsMaxDays {
		t.Fatalf("len(daily) = %d, want capped %d", got, analyticsMaxDays)
	}
	if got := buildAnalyticsDaily(start, 0, nil, nil); got == nil || len(got) != 0 {
		t.Fatalf("buildAnalyticsDaily(days=0) = %#v, want empty non-nil slice", got)
	}
	if got := buildAnalyticsDaily(start, -3, nil, nil); got == nil || len(got) != 0 {
		t.Fatalf("buildAnalyticsDaily(days=-3) = %#v, want empty non-nil slice", got)
	}
}

// TestAnalyticsRouteRegistration 确认 /analytics 挂在运营路由下（不连数据库，
// 只遍历路由表），避免以后重构路由时把面板端点漏掉。
func TestAnalyticsRouteRegistration(t *testing.T) {
	app := New(nil, config.Config{OperatorAPIPath: "cp-7f3c"}, nil)
	mux, ok := app.Handler().(*chi.Mux)
	if !ok {
		t.Fatal("Handler() did not return a chi router")
	}
	routes := make(map[string]bool)
	if err := chi.Walk(mux, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		routes[method+" "+route] = true
		return nil
	}); err != nil {
		t.Fatalf("walk routes: %v", err)
	}
	const want = "GET /api/v1/cp-7f3c/analytics"
	if !routes[want] {
		t.Fatalf("route %q is not registered", want)
	}
}

// TestAnalyticsViewShape 锁定响应字段名，避免控制台与后端契约漂移：
// window_days / totals / daily / top_products / expiring_codes 必须原样存在。
func TestAnalyticsViewShape(t *testing.T) {
	if analyticsTopProductLimit != 5 {
		t.Fatalf("analyticsTopProductLimit = %d, want 5", analyticsTopProductLimit)
	}
	if analyticsExpiringDays != 7 {
		t.Fatalf("analyticsExpiringDays = %d, want 7", analyticsExpiringDays)
	}
	view := analyticsView{
		WindowDays:  30,
		GeneratedAt: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
		Totals:      analyticsTotals{Redemptions: 12, Downloads: 34, Refunds: 2, ActiveEntitlements: 56},
		Daily: buildAnalyticsDaily(
			time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC), 30,
			map[string]int{"2026-11-02": 1}, map[string]int{"2026-11-02": 2},
		),
		TopProducts:        []analyticsTopProduct{{ProductID: "prod-1", Name: "示例商品", Redemptions: 3, Downloads: 4}},
		ExpiringCodes:      5,
		ExpiringWithinDays: analyticsExpiringDays,
	}
	payload, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal analyticsView: %v", err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("unmarshal analyticsView: %v", err)
	}
	for _, key := range []string{"window_days", "generated_at", "totals", "daily", "top_products", "expiring_codes", "expiring_within_days"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("response is missing %q; got %s", key, payload)
		}
	}
	var totals map[string]json.RawMessage
	if err := json.Unmarshal(decoded["totals"], &totals); err != nil {
		t.Fatalf("unmarshal totals: %v", err)
	}
	for _, key := range []string{"redemptions", "downloads", "refunds", "active_entitlements"} {
		if _, ok := totals[key]; !ok {
			t.Fatalf("totals is missing %q; got %s", key, decoded["totals"])
		}
	}
	var daily []map[string]any
	if err := json.Unmarshal(decoded["daily"], &daily); err != nil {
		t.Fatalf("unmarshal daily: %v", err)
	}
	if len(daily) != 30 {
		t.Fatalf("len(daily) = %d, want 30", len(daily))
	}
	for _, key := range []string{"date", "redemptions", "downloads"} {
		if _, ok := daily[0][key]; !ok {
			t.Fatalf("daily point is missing %q; got %v", key, daily[0])
		}
	}
	var top []map[string]any
	if err := json.Unmarshal(decoded["top_products"], &top); err != nil {
		t.Fatalf("unmarshal top_products: %v", err)
	}
	if len(top) != 1 {
		t.Fatalf("len(top_products) = %d, want 1", len(top))
	}
	for _, key := range []string{"product_id", "name", "redemptions", "downloads"} {
		if _, ok := top[0][key]; !ok {
			t.Fatalf("top product is missing %q; got %v", key, top[0])
		}
	}
}
