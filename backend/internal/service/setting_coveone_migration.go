package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	coveOneMigrationCacheTTL  = 5 * time.Second
	coveOneMigrationDBTimeout = 5 * time.Second

	coveOneMigrationSecretPurpose = "sub2api/coveone-migration/v1"
	// coveOneMigrationJWTPrefix 标记由 JWT 密钥派生密钥加密的密文，之后再配置固定加密密钥也能解密。
	coveOneMigrationJWTPrefix = "jwt-v1:"
)

// storedCoveOneMigrationConfig 是落库格式。
type storedCoveOneMigrationConfig struct {
	Enabled bool `json:"enabled"`
	// SharedSecret 为密文。
	SharedSecret  string `json:"shared_secret"`
	CallbackURL   string `json:"callback_url"`
	APIBaseURL    string `json:"api_base_url"`
	SettleSeconds int    `json:"settle_seconds"`
}

type cachedCoveOneMigrationConfig struct {
	config    config.CoveOneMigrationConfig
	expiresAt time.Time
}

// CoveOneMigrationSettings 是返回给管理后台的配置，不含共享密钥。
type CoveOneMigrationSettings struct {
	Enabled         bool   `json:"enabled"`
	HasSharedSecret bool   `json:"has_shared_secret"`
	CallbackURL     string `json:"callback_url"`
	APIBaseURL      string `json:"api_base_url"`
	SettleSeconds   int    `json:"settle_seconds"`
}

type CoveOneMigrationSettingsInput struct {
	Enabled bool `json:"enabled"`
	// SharedSecret 留空表示保留现有密钥。
	SharedSecret string `json:"shared_secret"`
	CallbackURL  string `json:"callback_url"`
	APIBaseURL   string `json:"api_base_url"`
	// SettleSeconds 省略时使用默认值。
	SettleSeconds *int `json:"settle_seconds"`
}

// GetCoveOneMigrationConfig 返回当前迁移配置，含明文共享密钥，禁止写日志。
// 已迁移用户的每个网关请求都会读取，故带短 TTL 缓存；保存后本节点立即生效，其他节点最迟 5 秒。
func (s *SettingService) GetCoveOneMigrationConfig(ctx context.Context) (config.CoveOneMigrationConfig, error) {
	if s == nil {
		return config.CoveOneMigrationConfig{}, nil
	}
	if cached, ok := s.coveOneMigrationCache.Load().(*cachedCoveOneMigrationConfig); ok && time.Now().Before(cached.expiresAt) {
		return cached.config, nil
	}
	result, err, _ := s.coveOneMigrationSF.Do("coveone_migration_config", func() (any, error) {
		// 独立 context：断开请求取消链，避免客户端断连影响共享结果
		dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), coveOneMigrationDBTimeout)
		defer cancel()
		cfg, err := s.loadCoveOneMigrationConfig(dbCtx)
		if err == nil {
			s.storeCoveOneMigrationCache(cfg)
		}
		return cfg, err
	})
	cfg, _ := result.(config.CoveOneMigrationConfig)
	return cfg, err
}

// GetCoveOneMigrationSettings 直读数据库，供管理后台展示。
func (s *SettingService) GetCoveOneMigrationSettings(ctx context.Context) (*CoveOneMigrationSettings, error) {
	cfg, err := s.loadCoveOneMigrationConfig(ctx)
	if err != nil {
		return nil, err
	}
	return newCoveOneMigrationSettings(cfg), nil
}

// UpdateCoveOneMigrationSettings 校验并保存迁移配置，立即刷新本节点缓存。
func (s *SettingService) UpdateCoveOneMigrationSettings(ctx context.Context, input CoveOneMigrationSettingsInput) (*CoveOneMigrationSettings, error) {
	cfg := config.CoveOneMigrationConfig{
		Enabled:       input.Enabled,
		SharedSecret:  input.SharedSecret,
		CallbackURL:   input.CallbackURL,
		APIBaseURL:    input.APIBaseURL,
		SettleSeconds: config.DefaultCoveOneMigrationSettleSeconds,
	}
	if input.SettleSeconds != nil {
		cfg.SettleSeconds = *input.SettleSeconds
	}
	cfg.Normalize()
	if cfg.SharedSecret == "" {
		current, err := s.loadCoveOneMigrationConfig(ctx)
		if err != nil {
			return nil, err
		}
		cfg.SharedSecret = current.SharedSecret
	}
	if err := cfg.Validate(); err != nil {
		return nil, infraerrors.BadRequest("COVEONE_MIGRATION_CONFIG_INVALID", err.Error())
	}

	ciphertext, err := s.encryptCoveOneMigrationSecret(cfg.SharedSecret)
	if err != nil {
		return nil, fmt.Errorf("encrypt coveone migration secret: %w", err)
	}
	data, err := json.Marshal(storedCoveOneMigrationConfig{
		Enabled:       cfg.Enabled,
		SharedSecret:  ciphertext,
		CallbackURL:   cfg.CallbackURL,
		APIBaseURL:    cfg.APIBaseURL,
		SettleSeconds: cfg.SettleSeconds,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal coveone migration config: %w", err)
	}
	if err := s.settingRepo.Set(ctx, SettingKeyCoveOneMigrationConfig, string(data)); err != nil {
		return nil, fmt.Errorf("save coveone migration config: %w", err)
	}
	s.storeCoveOneMigrationCache(cfg)
	return newCoveOneMigrationSettings(cfg), nil
}

// loadCoveOneMigrationConfig 从数据库读取配置；从未保存过时使用配置文件或环境变量。
func (s *SettingService) loadCoveOneMigrationConfig(ctx context.Context) (config.CoveOneMigrationConfig, error) {
	var fallback config.CoveOneMigrationConfig
	if s.cfg != nil {
		fallback = s.cfg.CoveOneMigration
	}
	if s.settingRepo == nil {
		return fallback, nil
	}
	raw, err := s.settingRepo.GetValue(ctx, SettingKeyCoveOneMigrationConfig)
	if errors.Is(err, ErrSettingNotFound) {
		return fallback, nil
	}
	if err != nil {
		return config.CoveOneMigrationConfig{}, fmt.Errorf("get coveone migration config: %w", err)
	}
	var stored storedCoveOneMigrationConfig
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		return config.CoveOneMigrationConfig{}, fmt.Errorf("parse coveone migration config: %w", err)
	}
	cfg := config.CoveOneMigrationConfig{
		Enabled:       stored.Enabled,
		CallbackURL:   stored.CallbackURL,
		APIBaseURL:    stored.APIBaseURL,
		SettleSeconds: stored.SettleSeconds,
	}
	if cfg.SharedSecret, err = s.decryptCoveOneMigrationSecret(stored.SharedSecret); err != nil {
		// 加密密钥已更换：停用迁移但保留其余配置，管理员重新填写密钥即可恢复。
		slog.Error("failed to decrypt coveone migration secret; migration is disabled until it is re-entered", "error", err)
		cfg.Enabled = false
	}
	return cfg, nil
}

func (s *SettingService) storeCoveOneMigrationCache(cfg config.CoveOneMigrationConfig) {
	s.coveOneMigrationCache.Store(&cachedCoveOneMigrationConfig{config: cfg, expiresAt: time.Now().Add(coveOneMigrationCacheTTL)})
}

// encryptCoveOneMigrationSecret 优先使用固定的 TOTP 加密密钥。未配置时该密钥每次启动都会变化，
// 改用由 JWT 密钥派生的密钥；JWT 密钥持久化在数据库中，重启后仍可解密。
func (s *SettingService) encryptCoveOneMigrationSecret(secret string) (string, error) {
	if secret == "" {
		return "", nil
	}
	if s.secretEncryptor != nil && s.cfg != nil && s.cfg.Totp.EncryptionKeyConfigured {
		return s.secretEncryptor.Encrypt(secret)
	}
	encryptor := newJWTDerivedCipher(s.cfg, coveOneMigrationSecretPurpose)
	if encryptor == nil {
		return "", errors.New("no encryption key is available")
	}
	ciphertext, err := encryptor.Encrypt(secret)
	return coveOneMigrationJWTPrefix + ciphertext, err
}

func (s *SettingService) decryptCoveOneMigrationSecret(ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	encryptor := s.secretEncryptor
	if encoded, ok := strings.CutPrefix(ciphertext, coveOneMigrationJWTPrefix); ok {
		ciphertext = encoded
		encryptor = newJWTDerivedCipher(s.cfg, coveOneMigrationSecretPurpose)
	}
	if encryptor == nil {
		return "", errors.New("no encryption key is available")
	}
	return encryptor.Decrypt(ciphertext)
}

func newCoveOneMigrationSettings(cfg config.CoveOneMigrationConfig) *CoveOneMigrationSettings {
	return &CoveOneMigrationSettings{
		Enabled:         cfg.Enabled,
		HasSharedSecret: cfg.SharedSecret != "",
		CallbackURL:     cfg.CallbackURL,
		APIBaseURL:      cfg.APIBaseURL,
		SettleSeconds:   cfg.SettleSeconds,
	}
}
