package api

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/YtMour/NOVER/server/internal/buildinfo"
	"github.com/YtMour/NOVER/server/internal/config"
	metricspkg "github.com/YtMour/NOVER/server/internal/metrics"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5/pgxpool"
)

type App struct {
	db        *pgxpool.Pool
	cfg       config.Config
	logger    *slog.Logger
	limit     *rateLimiter
	metrics   *metricspkg.Registry
	startedAt time.Time
}

func New(pool *pgxpool.Pool, cfg config.Config, logger *slog.Logger) *App {
	return &App{
		db: pool, cfg: cfg, logger: logger, limit: newRateLimiter(cfg.RedisURL),
		metrics:   metricspkg.New(buildinfo.Version, buildinfo.Commit),
		startedAt: time.Now(),
	}
}

func (a *App) Handler() http.Handler {
	r := chi.NewRouter()
	operatorPath := "/" + a.cfg.OperatorAPIPath
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(a.requestLogger)
	r.Use(middleware.Recoverer)
	r.Use(a.cors)
	r.Get("/healthz", a.health)
	r.Get("/readyz", a.ready)
	r.Get("/metrics", a.metricsHandler)
	// 公开 SEO 端点（v0.11）：给爬虫与链接预览用的服务端输出，只包含
	// 公开目录（ACTIVE 商品 / ACTIVE 空间），不含运营数据与租户私有数据。
	r.Get("/sitemap.xml", a.sitemap)
	r.Get("/robots.txt", a.robots)
	r.Get("/seo/site", a.seoSite)
	r.Get("/seo/product/{productID}", a.seoProduct)
	r.Get("/seo/spaces/{spaceSlug}/product/{productID}", a.seoSpaceProduct)
	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/meta", a.meta)
		r.Post("/invitations/accept", a.acceptInvitation)
		r.Get("/products", a.listPublicProducts)
		r.Get("/products/{productID}", a.publicProduct)
		r.Get("/products/{productID}/images/{imageID}", a.serveProductImage)
		r.Get("/spaces/{spaceSlug}/products", a.listSpaceProducts)
		r.Get("/spaces/{spaceSlug}/products/{productID}", a.publicSpaceProduct)
		r.Get("/spaces/{spaceSlug}/products/{productID}/images/{imageID}", a.serveSpaceProductImage)
		r.Post("/join-applications", a.createJoinApplication)
		r.Post(operatorPath+"/login", a.operatorLogin)
		r.Post(operatorPath+"/login/mfa", a.operatorLoginMFA)
		r.Post("/redeem", a.redeem)
		// 公开的兑换码状态查询：买家丢失交付链接后凭码自助找回。
		r.Post("/redeem/lookup", a.redeemLookup)
		r.Get("/delivery", a.delivery)
		a.mountBuyerDownloadRoutes(r)
		a.mountRefundWebhookRoutes(r)
		a.mountBuyerSupportRoutes(r)
		r.Post("/assets/{assetID}/ticket", a.createDownloadTicket)
		r.Get("/downloads/{token}", a.download)
		r.Route(operatorPath, func(r chi.Router) {
			r.Use(a.requireOperator)
			r.Get("/session", a.operatorSession)
			r.Post("/session/revoke", a.revokeOperatorSession)
			r.Post("/password", a.changeOperatorPassword)
			r.Get("/mfa", a.mfaStatus)
			r.Post("/mfa/setup", a.mfaSetup)
			r.Post("/mfa/enable", a.mfaEnable)
			r.Post("/mfa/disable", a.mfaDisable)
			r.Get("/sessions", a.listOperatorSessions)
			r.Post("/sessions/{sessionID}/revoke", a.revokeOperatorSessionByID)
			r.Post("/sessions/revoke-others", a.revokeOtherOperatorSessions)
			r.With(a.requirePermission(permissionAuditRead)).Get("/audit-events", a.listAuditEvents)
			a.mountOperatorAuditExportRoutes(r)
			a.mountOperatorAuditJobRoutes(r)
			r.With(a.requirePermission(permissionActivityRead)).Get("/ops/health", a.getOpsHealth)
			a.mountOperatorWebhookRoutes(r)
			r.With(a.requirePermission(permissionApplicationRead)).Get("/applications", a.listJoinApplications)
			r.With(a.requirePermission(permissionApplicationReview)).Post("/applications/{applicationID}/review", a.reviewJoinApplication)
			r.With(a.requirePermission(permissionSettingsRead)).Get("/settings", a.getPlatformSettings)
			r.With(a.requirePermission(permissionSettingsRead)).Get("/system/status", a.systemStatus)
			r.With(a.requirePermission(permissionSettingsManage)).Put("/settings", a.updatePlatformSettings)
			a.mountTenantSecurityRoutes(r)
			r.With(a.requirePermission(permissionMemberRead)).Get("/members", a.listTenantMembers)
			r.With(a.requirePermission(permissionMemberManage)).Post("/members", a.createTenantMember)
			r.With(a.requirePermission(permissionMemberManage)).Patch("/members/{membershipID}", a.updateTenantMember)
			r.With(a.requirePermission(permissionMemberManage)).Get("/members/invitations", a.listMemberInvitations)
			r.With(a.requirePermission(permissionMemberManage)).Post("/members/invitations", a.createMemberInvitation)
			r.With(a.requirePermission(permissionMemberManage)).Post("/members/invitations/{invitationID}/revoke", a.revokeMemberInvitation)
			r.With(a.requirePermission(permissionMemberManage)).Post("/members/{membershipID}/password-reset", a.createPasswordReset)
			r.With(a.requirePermission(permissionProductRead)).Get("/products", a.listProducts)
			r.With(a.requirePermission(permissionActivityRead)).Get("/activity", a.adminActivity)
			r.With(a.requirePermission(permissionActivityRead)).Get("/analytics", a.adminAnalytics)
			a.mountOperatorDownloadRoutes(r)
			a.mountOperatorSupportRoutes(r)
			a.mountOperatorNotificationRoutes(r)
			r.With(a.requirePermission(permissionProductWrite)).Post("/products", a.createProduct)
			r.With(a.requirePermission(permissionProductWrite)).Put("/products/{productID}", a.updateProduct)
			r.With(a.requirePermission(permissionProductPublish)).Post("/products/{productID}/status", a.updateProductStatus)
			r.With(a.requirePermission(permissionFulfillmentWrite)).Post("/products/{productID}/assets", a.uploadAsset)
			r.With(a.requirePermission(permissionProductRead)).Get("/products/{productID}/assets", a.listProductAssets)
			r.With(a.requirePermission(permissionFulfillmentWrite)).Delete("/products/{productID}/assets/{assetID}", a.deleteDraftAsset)
			r.With(a.requirePermission(permissionProductRead)).Get("/products/{productID}/images", a.listProductImages)
			r.With(a.requirePermission(permissionProductWrite)).Post("/products/{productID}/images", a.uploadProductImage)
			r.With(a.requirePermission(permissionProductWrite)).Put("/products/{productID}/images/order", a.reorderProductImages)
			r.With(a.requirePermission(permissionProductRead)).Get("/products/{productID}/images/{imageID}", a.serveOperatorProductImage)
			r.With(a.requirePermission(permissionProductWrite)).Patch("/products/{productID}/images/{imageID}", a.updateProductImageAltText)
			r.With(a.requirePermission(permissionProductWrite)).Delete("/products/{productID}/images/{imageID}", a.deleteProductImage)
			r.With(a.requirePermission(permissionProductRead)).Get("/products/{productID}/releases", a.listProductReleases)
			r.With(a.requirePermission(permissionProductWrite)).Post("/products/{productID}/releases", a.createProductRelease)
			r.With(a.requirePermission(permissionProductPublish)).Post("/products/{productID}/releases/{releaseID}/status", a.updateProductReleaseStatus)
			r.With(a.requirePermission(permissionCodeIssue)).Post("/products/{productID}/codes", a.createCodes)
			r.With(a.requirePermission(permissionCodeManage)).Post("/codes/{codeID}/action", a.updateCodeAction)
			r.With(a.requirePermission(permissionCodeManage)).Post("/codes/bulk-action", a.bulkCodeAction)
		})
	})
	return r
}

func (a *App) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'self'; object-src 'none'; frame-ancestors 'none'; form-action 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'")
		origin := r.Header.Get("Origin")
		if origin != "" && allowedOrigin(a.cfg.AllowedOrigins, origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func allowedOrigin(allowed []string, origin string) bool {
	for _, candidate := range allowed {
		if origin == candidate {
			return true
		}
	}
	return false
}
