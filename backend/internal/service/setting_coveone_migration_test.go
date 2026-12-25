//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type failingMigrationSettingRepo struct {
	SettingRepository
}

func (failingMigrationSettingRepo) GetValue(context.Context, string) (string, error) {
	return "", errors.New("db down")
}

func newMigrationSettingsTestConfig() *config.Config {
	cfg := &config.Config{}
	cfg.JWT.Secret = strings.Repeat("j", 32)
	cfg.CoveOneMigration.SettleSeconds = config.DefaultCoveOneMigrationSettleSeconds
	return cfg
}

func migrationSettingsTestInput() CoveOneMigrationSettingsInput {
	return CoveOneMigrationSettingsInput{
		Enabled:      true,
		SharedSecret: " " + migrationTestSecret + " ",
		CallbackURL:  "https://coveone.example.com/migrate/apinode/callback",
		APIBaseURL:   "https://api.coveone.example.com/",
	}
}

func TestMigrationSettingsSaveAndLoad(t *testing.T) {
	ctx := context.Background()
	cfg := newMigrationSettingsTestConfig()
	repo := &contentModerationTestSettingRepo{}
	svc := NewSettingService(repo, cfg)

	// 先读一次，使“未启用”的配置进入缓存，验证保存后立即生效。
	live, err := svc.GetCoveOneMigrationConfig(ctx)
	require.NoError(t, err)
	require.False(t, live.Enabled)

	saved, err := svc.UpdateCoveOneMigrationSettings(ctx, migrationSettingsTestInput())
	require.NoError(t, err)
	want := &CoveOneMigrationSettings{
		Enabled: true, HasSharedSecret: true, SettleSeconds: 10,
		CallbackURL: "https://coveone.example.com/migrate/apinode/callback",
		APIBaseURL:  "https://api.coveone.example.com",
	}
	require.Equal(t, want, saved)
	raw, err := json.Marshal(saved)
	require.NoError(t, err)
	require.NotContains(t, string(raw), migrationTestSecret)
	require.NotContains(t, repo.values[SettingKeyCoveOneMigrationConfig], migrationTestSecret)

	live, err = svc.GetCoveOneMigrationConfig(ctx)
	require.NoError(t, err)
	require.True(t, live.Enabled)
	require.Equal(t, migrationTestSecret, live.SharedSecret)

	// 未配置固定加密密钥时，重启后仍能解密；之后再配置固定密钥也不受影响。
	restarted := NewSettingService(repo, cfg)
	live, err = restarted.GetCoveOneMigrationConfig(ctx)
	require.NoError(t, err)
	require.Equal(t, migrationTestSecret, live.SharedSecret)
	fixedCfg := newMigrationSettingsTestConfig()
	fixedCfg.Totp.EncryptionKeyConfigured = true
	fixed := NewSettingService(repo, fixedCfg)
	fixed.secretEncryptor = reversibleEncryptor{}
	live, err = fixed.GetCoveOneMigrationConfig(ctx)
	require.NoError(t, err)
	require.Equal(t, migrationTestSecret, live.SharedSecret)

	// 省略密钥时保留原值，并改用固定加密密钥重新加密；停用后仍保留网关地址。
	input := migrationSettingsTestInput()
	input.Enabled = false
	input.SharedSecret = ""
	input.APIBaseURL = "https://new.coveone.example.com"
	settle := 0
	input.SettleSeconds = &settle
	saved, err = fixed.UpdateCoveOneMigrationSettings(ctx, input)
	require.NoError(t, err)
	require.False(t, saved.Enabled)
	require.True(t, saved.HasSharedSecret)
	require.Zero(t, saved.SettleSeconds)
	require.Contains(t, repo.values[SettingKeyCoveOneMigrationConfig], `"shared_secret":"enc:`)
	live, err = fixed.GetCoveOneMigrationConfig(ctx)
	require.NoError(t, err)
	require.Equal(t, migrationTestSecret, live.SharedSecret)
	require.Contains(t, infraerrors.Message(fixed.UserMigratedError()), "https://new.coveone.example.com")
}

func TestMigrationSettingsFallBackToConfigFile(t *testing.T) {
	ctx := context.Background()
	cfg := newMigrationSettingsTestConfig()
	cfg.CoveOneMigration = config.CoveOneMigrationConfig{
		Enabled: true, SharedSecret: migrationTestSecret, SettleSeconds: 15,
		CallbackURL: "https://coveone.example.com/callback", APIBaseURL: "https://api.coveone.example.com",
	}
	repo := &contentModerationTestSettingRepo{}
	svc := NewSettingService(repo, cfg)
	live, err := svc.GetCoveOneMigrationConfig(ctx)
	require.NoError(t, err)
	require.Equal(t, cfg.CoveOneMigration, live)

	// 首次保存时未填写密钥，沿用环境变量中的密钥；此后以数据库为准。
	input := migrationSettingsTestInput()
	input.SharedSecret = ""
	_, err = svc.UpdateCoveOneMigrationSettings(ctx, input)
	require.NoError(t, err)
	cfg.CoveOneMigration = config.CoveOneMigrationConfig{}
	live, err = NewSettingService(repo, cfg).GetCoveOneMigrationConfig(ctx)
	require.NoError(t, err)
	require.True(t, live.Enabled)
	require.Equal(t, migrationTestSecret, live.SharedSecret)
}

func TestMigrationSettingsRejectInvalid(t *testing.T) {
	negative := -1
	for field, mutate := range map[string]func(*CoveOneMigrationSettingsInput){
		"shared_secret":  func(in *CoveOneMigrationSettingsInput) { in.SharedSecret = "short" },
		"callback_url":   func(in *CoveOneMigrationSettingsInput) { in.CallbackURL = "http://coveone.example.com" },
		"api_base_url":   func(in *CoveOneMigrationSettingsInput) { in.APIBaseURL = "" },
		"settle_seconds": func(in *CoveOneMigrationSettingsInput) { in.SettleSeconds = &negative },
	} {
		repo := &contentModerationTestSettingRepo{}
		input := migrationSettingsTestInput()
		mutate(&input)
		_, err := NewSettingService(repo, newMigrationSettingsTestConfig()).UpdateCoveOneMigrationSettings(context.Background(), input)
		require.Equal(t, "COVEONE_MIGRATION_CONFIG_INVALID", infraerrors.Reason(err), field)
		require.Contains(t, infraerrors.Message(err), field)
		require.Empty(t, repo.values)
	}

	// 从未设置过密钥时不能启用。
	input := migrationSettingsTestInput()
	input.SharedSecret = ""
	_, err := NewSettingService(&contentModerationTestSettingRepo{}, newMigrationSettingsTestConfig()).UpdateCoveOneMigrationSettings(context.Background(), input)
	require.Contains(t, infraerrors.Message(err), "shared_secret")
}

func TestMigrationSettingsFailClosed(t *testing.T) {
	ctx := context.Background()
	cfg := newMigrationSettingsTestConfig()
	repo := &contentModerationTestSettingRepo{}
	_, err := NewSettingService(repo, cfg).UpdateCoveOneMigrationSettings(ctx, migrationSettingsTestInput())
	require.NoError(t, err)

	// 密文无法解密时停用迁移，但保留网关地址。
	otherCfg := newMigrationSettingsTestConfig()
	otherCfg.JWT.Secret = strings.Repeat("k", 32)
	svc := NewSettingService(repo, otherCfg)
	settings, err := svc.GetCoveOneMigrationSettings(ctx)
	require.NoError(t, err)
	require.False(t, settings.Enabled)
	require.False(t, settings.HasSharedSecret)
	require.Equal(t, "https://api.coveone.example.com", settings.APIBaseURL)

	// 数据库不可用时返回错误，不回退到配置文件。
	cfg.CoveOneMigration.Enabled = true
	svc = NewSettingService(failingMigrationSettingRepo{}, cfg)
	live, err := svc.GetCoveOneMigrationConfig(ctx)
	require.Error(t, err)
	require.False(t, live.Enabled)
	require.Equal(t, ErrUserMigrated, svc.UserMigratedError())
}
