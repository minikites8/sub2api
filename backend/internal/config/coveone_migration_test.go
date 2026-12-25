package config

import (
	"strings"
	"testing"
)

func TestCoveOneMigrationConfigFromEnv(t *testing.T) {
	resetViperWithJWTSecret(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if cfg.CoveOneMigration.Enabled || cfg.CoveOneMigration.SettleSeconds != 10 {
		t.Fatalf("unexpected defaults: enabled=%v settle_seconds=%d", cfg.CoveOneMigration.Enabled, cfg.CoveOneMigration.SettleSeconds)
	}

	t.Setenv("COVEONE_MIGRATION_ENABLED", "true")
	t.Setenv("COVEONE_MIGRATION_SHARED_SECRET", strings.Repeat("s", 32))
	t.Setenv("COVEONE_MIGRATION_CALLBACK_URL", "https://coveone.example.com/migrate/apinode/callback")
	t.Setenv("COVEONE_MIGRATION_API_BASE_URL", "https://api.coveone.example.com/")
	t.Setenv("COVEONE_MIGRATION_SETTLE_SECONDS", "15")
	resetViperWithJWTSecret(t)
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	want := CoveOneMigrationConfig{
		Enabled: true, SharedSecret: strings.Repeat("s", 32), SettleSeconds: 15,
		CallbackURL: "https://coveone.example.com/migrate/apinode/callback",
		APIBaseURL:  "https://api.coveone.example.com",
	}
	if cfg.CoveOneMigration != want {
		t.Fatalf("CoveOneMigration = %+v, want %+v", cfg.CoveOneMigration, want)
	}

	// 缺少密钥时不阻止启动，其余配置保留，待管理后台补全。
	t.Setenv("COVEONE_MIGRATION_SHARED_SECRET", "")
	resetViperWithJWTSecret(t)
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load() without shared secret error: %v", err)
	}
	want.Enabled, want.SharedSecret = false, ""
	if cfg.CoveOneMigration != want {
		t.Fatalf("CoveOneMigration without shared secret = %+v, want %+v", cfg.CoveOneMigration, want)
	}
}

func TestValidateCoveOneMigrationConfig(t *testing.T) {
	valid := CoveOneMigrationConfig{
		Enabled: true, SharedSecret: strings.Repeat("s", 32), SettleSeconds: 10,
		CallbackURL: "https://coveone.example.com/callback", APIBaseURL: "http://localhost:8080",
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("Validate() unexpected error: %v", err)
	}
	if err := (CoveOneMigrationConfig{}).Validate(); err != nil {
		t.Fatalf("disabled Validate() unexpected error: %v", err)
	}
	for field, mutate := range map[string]func(*CoveOneMigrationConfig){
		"shared_secret":  func(c *CoveOneMigrationConfig) { c.SharedSecret = "short" },
		"callback_url":   func(c *CoveOneMigrationConfig) { c.CallbackURL = "http://coveone.example.com" },
		"api_base_url":   func(c *CoveOneMigrationConfig) { c.APIBaseURL = "" },
		"settle_seconds": func(c *CoveOneMigrationConfig) { c.SettleSeconds = -1 },
	} {
		cfg := valid
		mutate(&cfg)
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "coveone_migration."+field) {
			t.Fatalf("Validate() with invalid %s = %v", field, err)
		}
	}
}
