package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// 商户运营分析（控制台「数据总览」面板）。
//
// 一个端点返回窗口内的四个总量、逐日序列、Top 商品与即将到期的兑换码，
// 让控制台不必为了一个面板并发拉取四个列表。口径固定：
//
//   - redemptions：窗口内 redeemed_at 非空的兑换码数量（REFUNDED 的码仍保留兑换时间，算作历史兑换）
//   - downloads：窗口内 result='STARTED' 的下载事件；FAILED 的失败尝试不计入
//   - refunds：窗口内 refunded_at 非空的兑换码数量（手工退款与外部 webhook 退款都算）
//   - active_entitlements：当前 status='ACTIVE' 且 valid_until > NOW() 的权益
//
// daily 以 UTC 自然日分桶（与数据库时间戳一致，不受客户端时区影响），窗口包含今天。
//
// 租户只来自已验证的运营会话（operatorIdentity），查询不接受任何前端租户参数。

const (
	analyticsDefaultDays     = 30
	analyticsMaxDays         = 90
	analyticsExpiringDays    = 7
	analyticsTopProductLimit = 5
	analyticsDateLayout      = "2006-01-02"
)

// analyticsQueryDays 是 /analytics?days= 允许的取值集合；其他值一律 400，
// 避免控制台与 API 对窗口长度产生歧义。
var analyticsQueryDays = []int{7, 30, 90}

type analyticsTotals struct {
	Redemptions        int `json:"redemptions"`
	Downloads          int `json:"downloads"`
	Refunds            int `json:"refunds"`
	ActiveEntitlements int `json:"active_entitlements"`
}

type analyticsDailyPoint struct {
	Date        string `json:"date"`
	Redemptions int    `json:"redemptions"`
	Downloads   int    `json:"downloads"`
}

type analyticsTopProduct struct {
	ProductID   string `json:"product_id"`
	Name        string `json:"name"`
	Redemptions int    `json:"redemptions"`
	Downloads   int    `json:"downloads"`
}

type analyticsView struct {
	WindowDays         int                   `json:"window_days"`
	GeneratedAt        time.Time             `json:"generated_at"`
	Totals             analyticsTotals       `json:"totals"`
	Daily              []analyticsDailyPoint `json:"daily"`
	TopProducts        []analyticsTopProduct `json:"top_products"`
	ExpiringCodes      int                   `json:"expiring_codes"`
	ExpiringWithinDays int                   `json:"expiring_within_days"`
}

// parseAnalyticsDays 校验 days 查询参数：缺省为 30，只接受 7/30/90。
func parseAnalyticsDays(r *http.Request) (int, error) {
	raw := strings.TrimSpace(r.URL.Query().Get("days"))
	if raw == "" {
		return analyticsDefaultDays, nil
	}
	days, err := strconv.Atoi(raw)
	if err != nil {
		return 0, errors.New("days is not an integer")
	}
	for _, allowed := range analyticsQueryDays {
		if days == allowed {
			return days, nil
		}
	}
	return 0, errors.New("days is not a supported window")
}

// analyticsWindowStart 返回窗口第一天（UTC 零点）。窗口包含今天，所以
// days=30 覆盖今天及之前 29 天，daily 恰好有 30 个点。
func analyticsWindowStart(now time.Time, days int) time.Time {
	if days < 1 {
		days = 1
	}
	utc := now.UTC()
	today := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
	return today.AddDate(0, 0, -(days - 1))
}

// buildAnalyticsDaily 把按日聚合的结果补齐成连续的 daily 序列：没有兑换或
// 下载的日期补 0，窗口外的日期直接丢弃。返回切片永不为 nil，JSON 里是 []。
func buildAnalyticsDaily(start time.Time, days int, redemptions, downloads map[string]int) []analyticsDailyPoint {
	if days < 0 {
		days = 0
	}
	if days > analyticsMaxDays {
		days = analyticsMaxDays
	}
	points := make([]analyticsDailyPoint, 0, days)
	for offset := 0; offset < days; offset++ {
		key := start.AddDate(0, 0, offset).Format(analyticsDateLayout)
		points = append(points, analyticsDailyPoint{
			Date:        key,
			Redemptions: redemptions[key],
			Downloads:   downloads[key],
		})
	}
	return points
}

// scanAnalyticsDayCounts 读取 (day, count) 结果集并按 YYYY-MM-DD 建索引。
func scanAnalyticsDayCounts(rows pgx.Rows) (map[string]int, error) {
	counts := make(map[string]int)
	for rows.Next() {
		var day time.Time
		var count int
		if err := rows.Scan(&day, &count); err != nil {
			return nil, err
		}
		counts[day.UTC().Format(analyticsDateLayout)] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return counts, nil
}

// analyticsDayCounts 是逐日聚合的公共执行路径：查询固定以 tenant_id=$1、
// 窗口起点 $2 为参数，调用方只提供聚合语句本身。
func (a *App) analyticsDayCounts(ctx context.Context, query, tenantID string, start time.Time) (map[string]int, error) {
	rows, err := a.db.Query(ctx, query, tenantID, start)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAnalyticsDayCounts(rows)
}

// adminAnalytics handles GET /analytics?days=7|30|90 (activity.read).
func (a *App) adminAnalytics(w http.ResponseWriter, r *http.Request) {
	identity, ok := operatorIdentityFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "operator_auth_required", "Operator sign-in is required.")
		return
	}
	days, err := parseAnalyticsDays(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_window_days", "Use days=7, days=30, or days=90.")
		return
	}
	tenantID := identity.TenantID
	if tenantID == "" {
		tenantID = defaultTenantID
	}
	now := time.Now().UTC()
	start := analyticsWindowStart(now, days)
	view := analyticsView{
		WindowDays:         days,
		GeneratedAt:        now,
		Daily:              make([]analyticsDailyPoint, 0, days),
		TopProducts:        make([]analyticsTopProduct, 0, analyticsTopProductLimit),
		ExpiringWithinDays: analyticsExpiringDays,
	}

	// 四个总量一次往返取完；子查询都带 tenant_id，跨租户不可见。
	if err := a.db.QueryRow(r.Context(), `
		SELECT
			(SELECT COUNT(*) FROM redeem_codes WHERE tenant_id=$1 AND redeemed_at IS NOT NULL AND redeemed_at >= $2),
			(SELECT COUNT(*) FROM download_events WHERE tenant_id=$1 AND result='STARTED' AND created_at >= $2),
			(SELECT COUNT(*) FROM redeem_codes WHERE tenant_id=$1 AND refunded_at IS NOT NULL AND refunded_at >= $2),
			(SELECT COUNT(*) FROM entitlements WHERE tenant_id=$1 AND status='ACTIVE' AND valid_until > NOW())`,
		tenantID, start).
		Scan(&view.Totals.Redemptions, &view.Totals.Downloads, &view.Totals.Refunds, &view.Totals.ActiveEntitlements); err != nil {
		a.logError(r, "load analytics totals failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The analytics summary could not be loaded.")
		return
	}

	redemptions, err := a.analyticsDayCounts(r.Context(), `
		SELECT (redeemed_at AT TIME ZONE 'UTC')::date AS day, COUNT(*)
		FROM redeem_codes
		WHERE tenant_id=$1 AND redeemed_at IS NOT NULL AND redeemed_at >= $2
		GROUP BY day`, tenantID, start)
	if err != nil {
		a.logError(r, "load analytics daily redemptions failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The analytics summary could not be loaded.")
		return
	}
	downloads, err := a.analyticsDayCounts(r.Context(), `
		SELECT (created_at AT TIME ZONE 'UTC')::date AS day, COUNT(*)
		FROM download_events
		WHERE tenant_id=$1 AND result='STARTED' AND created_at >= $2
		GROUP BY day`, tenantID, start)
	if err != nil {
		a.logError(r, "load analytics daily downloads failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The analytics summary could not be loaded.")
		return
	}
	view.Daily = buildAnalyticsDaily(start, days, redemptions, downloads)

	// Top 商品按窗口内「兑换 + 下载」排序；完全没有活动的商品不进榜单。
	topRows, err := a.db.Query(r.Context(), `
		WITH redeemed AS (
			SELECT product_id, COUNT(*)::int AS n
			FROM redeem_codes
			WHERE tenant_id=$1 AND redeemed_at IS NOT NULL AND redeemed_at >= $2
			GROUP BY product_id
		), downloaded AS (
			SELECT e.product_id, COUNT(*)::int AS n
			FROM download_events de
			JOIN entitlements e ON e.id=de.entitlement_id AND e.tenant_id=de.tenant_id
			WHERE de.tenant_id=$1 AND de.result='STARTED' AND de.created_at >= $2
			GROUP BY e.product_id
		)
		SELECT p.id, p.name, COALESCE(r.n, 0), COALESCE(d.n, 0)
		FROM products p
		LEFT JOIN redeemed r ON r.product_id=p.id
		LEFT JOIN downloaded d ON d.product_id=p.id
		WHERE p.tenant_id=$1 AND (COALESCE(r.n, 0) + COALESCE(d.n, 0)) > 0
		ORDER BY (COALESCE(r.n, 0) + COALESCE(d.n, 0)) DESC, p.name ASC
		LIMIT $3`, tenantID, start, analyticsTopProductLimit)
	if err != nil {
		a.logError(r, "load analytics top products failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The analytics summary could not be loaded.")
		return
	}
	defer topRows.Close()
	for topRows.Next() {
		var item analyticsTopProduct
		if err := topRows.Scan(&item.ProductID, &item.Name, &item.Redemptions, &item.Downloads); err != nil {
			a.logError(r, "scan analytics top product failed", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "The analytics summary could not be loaded.")
			return
		}
		view.TopProducts = append(view.TopProducts, item)
	}
	if err := topRows.Err(); err != nil {
		a.logError(r, "iterate analytics top products failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The analytics summary could not be loaded.")
		return
	}

	// 即将到期且仍可兑换：还没被兑换（ASSIGNED）且 expires_at 落在未来 7 天内。
	// 上下界都用参数显式传入，避免把窗口长度拼进 SQL。
	expiringUntil := now.AddDate(0, 0, analyticsExpiringDays)
	if err := a.db.QueryRow(r.Context(), `
		SELECT COUNT(*)
		FROM redeem_codes
		WHERE tenant_id=$1 AND status='ASSIGNED' AND expires_at > $2 AND expires_at <= $3`,
		tenantID, now, expiringUntil).Scan(&view.ExpiringCodes); err != nil {
		a.logError(r, "load analytics expiring codes failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "The analytics summary could not be loaded.")
		return
	}

	writeJSON(w, http.StatusOK, view)
}
