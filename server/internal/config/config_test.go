package config

import "testing"

func setRequiredConfig(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "postgres://nover:pass@localhost/nover")
	t.Setenv("ADMIN_USERNAME", "test-operator")
	t.Setenv("ADMIN_PASSWORD", "test-password")
	t.Setenv("OPERATOR_TOKEN_KEY", "test-operator-token-key-with-32-bytes-min")
	t.Setenv("REDEEM_HMAC_KEY", "test-redeem-hmac-key-with-32-bytes-min")
	t.Setenv("ACCESS_TOKEN_KEY", "test-access-token-key-with-32-bytes-min")
	t.Setenv("MAX_UPLOAD_BYTES", "1024")
	// Keep optional Redis off unless a test turns it on.
	t.Setenv("REDIS_URL", "")
}

func TestLoadDevelopmentConfig(t *testing.T) {
	setRequiredConfig(t)
	t.Setenv("APP_ENV", "development")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Environment != "development" || cfg.MaxUploadBytes != 1024 || len(cfg.AllowedOrigins) != 2 {
		t.Fatalf("unexpected config values: %+v", cfg)
	}
}

func TestLoadParsesMultipleAllowedOrigins(t *testing.T) {
	setRequiredConfig(t)
	t.Setenv("ALLOWED_ORIGINS", "https://store.example.com/, https://console.example.com")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.AllowedOrigins) != 2 || cfg.AllowedOrigins[0] != "https://store.example.com" || cfg.AllowedOrigins[1] != "https://console.example.com" {
		t.Fatalf("unexpected origins: %#v", cfg.AllowedOrigins)
	}
}

func TestLoadProductionRejectsSampleSecrets(t *testing.T) {
	setRequiredConfig(t)
	t.Setenv("APP_ENV", "production")
	t.Setenv("ADMIN_USERNAME", "admin")
	t.Setenv("ADMIN_PASSWORD", "admin")
	if _, err := Load(); err == nil {
		t.Fatal("production config accepted the sample operator credentials")
	}
}

func TestLoadProductionRequiresAllowedEnvironmentName(t *testing.T) {
	setRequiredConfig(t)
	t.Setenv("APP_ENV", "staging")
	if _, err := Load(); err == nil {
		t.Fatal("unsupported environment should be rejected")
	}
}

func TestLoadRejectsInvalidOperatorAPIPath(t *testing.T) {
	setRequiredConfig(t)
	t.Setenv("OPERATOR_API_PATH", "/admin")
	if _, err := Load(); err == nil {
		t.Fatal("operator API path with slashes should be rejected")
	}
}

func TestLoadAcceptsOperatorTokenPrevious(t *testing.T) {
	setRequiredConfig(t)
	t.Setenv("OPERATOR_TOKEN_KEY_PREVIOUS", "previous-operator-token-key-with-32-bytes")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if string(cfg.OperatorTokenPrevious) != "previous-operator-token-key-with-32-bytes" {
		t.Fatalf("previous operator token key = %q", string(cfg.OperatorTokenPrevious))
	}
}

func TestLoadWithoutOperatorTokenPreviousDisablesRotation(t *testing.T) {
	setRequiredConfig(t)
	t.Setenv("OPERATOR_TOKEN_KEY_PREVIOUS", "")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.OperatorTokenPrevious) != 0 {
		t.Fatalf("previous operator token key should stay empty, got %q", string(cfg.OperatorTokenPrevious))
	}
}

func TestLoadRejectsShortOperatorTokenPrevious(t *testing.T) {
	setRequiredConfig(t)
	t.Setenv("OPERATOR_TOKEN_KEY_PREVIOUS", "too-short-for-rotation")
	if _, err := Load(); err == nil {
		t.Fatal("previous operator token key shorter than 32 characters should be rejected")
	}
}

func TestLoadWithoutRedisURLKeepsProcessLocalLimits(t *testing.T) {
	setRequiredConfig(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RedisURL != "" {
		t.Fatalf("RedisURL = %q, want empty", cfg.RedisURL)
	}
}

func TestLoadAcceptsRedisURL(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "host and port", raw: "redis://127.0.0.1:6379", want: "redis://127.0.0.1:6379"},
		{name: "password and database", raw: "redis://:s3cret@redis.internal:6380/2", want: "redis://:s3cret@redis.internal:6380/2"},
		{name: "surrounding whitespace", raw: "  redis://redis:6379/0  ", want: "redis://redis:6379/0"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			setRequiredConfig(t)
			t.Setenv("REDIS_URL", test.raw)
			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.RedisURL != test.want {
				t.Fatalf("RedisURL = %q, want %q", cfg.RedisURL, test.want)
			}
		})
	}
}

func TestLoadRejectsInvalidRedisURL(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{name: "tls scheme", raw: "rediss://127.0.0.1:6379"},
		{name: "wrong scheme", raw: "http://127.0.0.1:6379"},
		{name: "missing port is not enough for a bad host", raw: "redis://:6379"},
		{name: "bad port", raw: "redis://127.0.0.1:redis"},
		{name: "bad database", raw: "redis://127.0.0.1:6379/cache"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			setRequiredConfig(t)
			t.Setenv("REDIS_URL", test.raw)
			if _, err := Load(); err == nil {
				t.Fatalf("REDIS_URL %q should be rejected at startup", test.raw)
			}
		})
	}
}
