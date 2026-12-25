package service

import (
	"context"
	"log/slog"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/migrationproto"
)

// UserMigratedBaseURLKey 是 ErrUserMigrated 元数据中 CoveOne 网关地址的键。
const UserMigratedBaseURLKey = "base_url"

// ErrUserMigrated 可用于 errors.Is；对外返回时优先用 UserMigratedError 附带新地址。
var ErrUserMigrated = infraerrors.Forbidden(migrationproto.ReasonUserMigrated, "该账号已迁移到 CoveOne，API Key 保持不变，请更换 BASE_URL。")

// UserMigratedError 返回带当前 CoveOne 网关地址的 ErrUserMigrated；未配置地址或读取失败时原样返回。
func (s *SettingService) UserMigratedError() *infraerrors.ApplicationError {
	cfg, err := s.GetCoveOneMigrationConfig(context.Background())
	if err != nil {
		slog.Warn("failed to load coveone migration config for migrated user", "error", err)
	}
	if cfg.APIBaseURL == "" {
		return ErrUserMigrated
	}
	baseURL := cfg.APIBaseURL
	return infraerrors.Forbidden(
		ErrUserMigrated.Reason,
		"该账号已迁移到 CoveOne。请将 BASE_URL 改为 "+baseURL+"，API Key 保持不变。",
	).WithMetadata(map[string]string{UserMigratedBaseURLKey: baseURL})
}

// UserMigratedError 供网关排队和 WebSocket 每轮复验复用。
func (s *APIKeyService) UserMigratedError() *infraerrors.ApplicationError {
	return s.settingService.UserMigratedError()
}

// InactiveUserError 区分已迁移与其他不可用状态，供登录和刷新令牌等路径复用。
func (s *AuthService) InactiveUserError(user *User) error {
	if user == nil || !user.IsMigrated() {
		return ErrUserNotActive
	}
	if s == nil {
		return ErrUserMigrated
	}
	return s.settingService.UserMigratedError()
}
