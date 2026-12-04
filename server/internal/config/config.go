package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/YtMour/NOVER/server/internal/redisx"
)

type Config struct {
	Environment           string
	Port                  string
	DatabaseURL           string
	AdminUsername         string
	AdminPassword         string
	OperatorTokenKey      []byte
	OperatorTokenPrevious []byte // optional: retired key kept valid during rotation
	RedeemHMACKey         []byte
	AccessTokenKey        []byte
	RefundWebhookSecret   []byte
	StorageDir            string
	MaxUploadBytes        int64
	// StorageSoftLimitBytes is an observation-only quota for the private
	// STORAGE_DIR volume (assets plus support-ticket attachments). Zero means
	// "not configured": /system/status and /metrics still report the used bytes
	// but the ratio stays 0 and nothing is ever over the limit. It never blocks
	// an upload -- the platform only warns the operator.
	StorageSoftLimitBytes int64
	AllowedOrigins        []string
	OperatorAPIPath       string
	DefaultTenantName     string
	DownloadTTLSeconds    int
	// RedisURL is optional. When set, rate-limit counters are shared across
	// instances; when empty the API keeps process-local counters. It is
	// validated at startup so a typo fails fast instead of silently leaving
	// every instance with its own quota.
	RedisURL string
}

func Load() (Config, error) {
	cfg := Config{
		Environment:      env("APP_ENV", "development"),
		Port:             env("PORT", "8080"),
		DatabaseURL:      os.Getenv("DATABASE_URL"),
		AdminUsername:    env("ADMIN_USERNAME", "admin"),
		AdminPassword:    env("ADMIN_PASSWORD", "admin"),
		OperatorTokenKey: []byte(os.Getenv("OPERATOR_TOKEN_KEY")),
		// Optional: empty disables the rotation fallback. When set it must be a
		// real secret, so a short value fails startup instead of silently
		// leaving half of the rotation window unprotected.
		OperatorTokenPrevious: []byte(os.Getenv("OPERATOR_TOKEN_KEY_PREVIOUS")),
		RedeemHMACKey:         []byte(os.Getenv("REDEEM_HMAC_KEY")),
		AccessTokenKey:        []byte(os.Getenv("ACCESS_TOKEN_KEY")),
		// Optional: an empty secret disables the external refund webhook and the
		// endpoint answers 404 refund_webhook_disabled. When set it must be a
		// real signing secret, so a short value fails startup instead of
		// silently accepting weak signatures.
		RefundWebhookSecret: []byte(os.Getenv("REFUND_WEBHOOK_SECRET")),
		StorageDir:          env("STORAGE_DIR", "./runtime-data/files"),
		AllowedOrigins:      originList(),
		OperatorAPIPath:     env("OPERATOR_API_PATH", "cp-7f3c"),
		DefaultTenantName:   env("DEFAULT_TENANT_NAME", "知屿默认空间"),
		DownloadTTLSeconds:  300,
		RedisURL:            strings.TrimSpace(os.Getenv("REDIS_URL")),
	}
	if cfg.DatabaseURL == "" {
		return Config{}, errors.New("DATABASE_URL is required")
	}
	if cfg.AdminUsername == "" || cfg.AdminPassword == "" {
		return Config{}, errors.New("ADMIN_USERNAME and ADMIN_PASSWORD are required")
	}
	if cfg.DefaultTenantName == "" {
		return Config{}, errors.New("DEFAULT_TENANT_NAME is required")
	}
	if len(cfg.AllowedOrigins) == 0 {
		return Config{}, errors.New("ALLOWED_ORIGINS must contain at least one origin")
	}
	if len(cfg.OperatorTokenKey) < 32 {
		return Config{}, errors.New("OPERATOR_TOKEN_KEY must contain at least 32 characters")
	}
	if len(cfg.OperatorTokenPrevious) > 0 && len(cfg.OperatorTokenPrevious) < 32 {
		return Config{}, errors.New("OPERATOR_TOKEN_KEY_PREVIOUS must be empty (rotation finished) or contain at least 32 characters")
	}
	if len(cfg.RedeemHMACKey) < 32 {
		return Config{}, errors.New("REDEEM_HMAC_KEY must contain at least 32 characters")
	}
	if len(cfg.AccessTokenKey) < 32 {
		return Config{}, errors.New("ACCESS_TOKEN_KEY must contain at least 32 characters")
	}
	if len(cfg.RefundWebhookSecret) > 0 && len(cfg.RefundWebhookSecret) < 32 {
		return Config{}, errors.New("REFUND_WEBHOOK_SECRET must be empty (disabled) or contain at least 32 characters")
	}
	if cfg.Environment != "development" && cfg.Environment != "production" {
		return Config{}, errors.New("APP_ENV must be development or production")
	}
	if !validRouteSegment(cfg.OperatorAPIPath) {
		return Config{}, errors.New("OPERATOR_API_PATH must be a 4-64 character lowercase route segment")
	}
	// Optional shared rate limiting. A malformed URL must fail startup: a
	// silent fallback would hide a typo and leave instances with private
	// quotas while the operator believes the counter is shared.
	if cfg.RedisURL != "" {
		if _, err := redisx.ParseURL(cfg.RedisURL); err != nil {
			return Config{}, fmt.Errorf("REDIS_URL is invalid: %w", err)
		}
	}
	if cfg.Environment == "production" && (cfg.AdminUsername == "admin" || cfg.AdminPassword == "admin" || string(cfg.OperatorTokenKey) == "local-operator-token-key-change-me-0123456789" || string(cfg.RedeemHMACKey) == "local-redeem-hmac-key-change-me-0123456789" || string(cfg.AccessTokenKey) == "local-access-token-key-change-me-0123456789") {
		return Config{}, errors.New("production environment requires replacing the sample credentials and secrets")
	}
	maxUpload, err := strconv.ParseInt(env("MAX_UPLOAD_BYTES", "524288000"), 10, 64)
	if err != nil || maxUpload < 1 {
		return Config{}, fmt.Errorf("MAX_UPLOAD_BYTES must be a positive integer")
	}
	cfg.MaxUploadBytes = maxUpload
	// Optional storage soft limit. A negative or non-numeric value must fail
	// startup instead of silently disabling the warning: an operator who wrote
	// a typo needs to know the quota is not being observed at all.
	softLimit, err := strconv.ParseInt(env("STORAGE_SOFT_LIMIT_BYTES", "0"), 10, 64)
	if err != nil || softLimit < 0 {
		return Config{}, fmt.Errorf("STORAGE_SOFT_LIMIT_BYTES must be zero (disabled) or a positive integer")
	}
	cfg.StorageSoftLimitBytes = softLimit
	return cfg, nil
}

func validRouteSegment(value string) bool {
	if len(value) < 4 || len(value) > 64 {
		return false
	}
	for index, character := range value {
		if (character >= 'a' && character <= 'z') || (character >= '0' && character <= '9') || (index > 0 && (character == '-' || character == '_')) {
			continue
		}
		return false
	}
	return true
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func originList() []string {
	value := os.Getenv("ALLOWED_ORIGINS")
	if value == "" {
		value = env("ALLOWED_ORIGIN", "http://localhost:45173,http://localhost:46173")
	}
	result := make([]string, 0, 2)
	for _, item := range strings.Split(value, ",") {
		if origin := strings.TrimSpace(strings.TrimRight(item, "/")); origin != "" {
			result = append(result, origin)
		}
	}
	return result
}
