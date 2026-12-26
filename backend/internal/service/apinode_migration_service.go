package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/migrationproto"
	"go.uber.org/zap"
)

var (
	ErrMigrationDisabled        = infraerrors.NotFound("MIGRATION_DISABLED", "未开放迁移到 CoveOne")
	ErrMigrationInvalidIntent   = infraerrors.BadRequest("MIGRATION_INVALID_INTENT", "迁移链接无效，请从 CoveOne 重新发起")
	ErrMigrationIntentExpired   = infraerrors.BadRequest("MIGRATION_INTENT_EXPIRED", "迁移链接已过期，请从 CoveOne 重新发起")
	ErrMigrationNotAcknowledged = infraerrors.BadRequest("MIGRATION_NOT_ACKNOWLEDGED", "请先确认迁移须知")
	ErrMigrationEmailMismatch   = infraerrors.BadRequest("MIGRATION_EMAIL_MISMATCH", "输入的 CoveOne 邮箱与目标账号不一致")
	ErrMigrationPreviewStale    = infraerrors.Conflict("MIGRATION_PREVIEW_STALE", "账号数据已变化，请重新核对后确认")
	ErrMigrationTargetTaken     = infraerrors.Conflict("MIGRATION_TARGET_TAKEN", "该 CoveOne 账号已接收过其他账号的迁移")
	ErrMigrationUnavailable     = infraerrors.ServiceUnavailable("MIGRATION_UNAVAILABLE", "暂时无法确认是否有进行中的请求，请稍后重试")
	ErrMigrationInvalidAck      = infraerrors.BadRequest("MIGRATION_INVALID_ACK", "invalid migration ack")

	ErrMigrationExportNotFound   = infraerrors.NotFound(migrationproto.ReasonExportNotFound, "migration export not found")
	ErrMigrationSettling         = infraerrors.Conflict(migrationproto.ReasonSettling, "late usage is still settling")
	ErrMigrationAlreadyCompleted = infraerrors.Conflict(migrationproto.ReasonAlreadyCompleted, "migration is already completed")
	ErrMigrationNotClaimed       = infraerrors.Conflict(migrationproto.ReasonNotClaimed, "migration export has not been claimed")
)

// 导出记录状态。
const (
	MigrationExportFrozen    = "frozen"
	MigrationExportClaimed   = "claimed"
	MigrationExportCompleted = "completed"
)

// 阻止确认迁移的原因。
const (
	MigrationBlockerNotRegularUser        = "NOT_REGULAR_USER"
	MigrationBlockerInflightRequests      = "INFLIGHT_REQUESTS"
	MigrationBlockerFrozenBalance         = "FROZEN_BALANCE"
	MigrationBlockerPendingPayment        = "PENDING_PAYMENT"
	MigrationBlockerOutstandingAutoCredit = "OUTSTANDING_AUTO_CREDIT"
)

// 预览页对单个 Key 的判定。
const (
	MigrationKeyImport          = "import"
	MigrationKeyNeedsLimitClear = "needs_limit_clear"
	MigrationKeySkip            = "skip"
)

// migrationSettlingRetrySeconds 是等待并发或迟到用量时建议的轮询间隔。
const migrationSettlingRetrySeconds = 3

// ApinodeMigrationSnapshot 是同一事务内读取的用户资产。金额均为固定 8 位小数的 USD 字符串。
type ApinodeMigrationSnapshot struct {
	Email              string
	Role               string
	Status             string
	PaidUSD            string
	GiftUSD            string
	DebtUSD            string
	AffiliateUSD       string
	FrozenAffiliateUSD string
	IsPaidUser         bool

	HasFrozenBalance         bool
	HasPendingPayment        bool
	HasOutstandingAutoCredit bool

	Subscriptions []ApinodeMigrationSubscription
	Keys          []ApinodeMigrationSourceKey
}

type ApinodeMigrationSubscription struct {
	GroupName string    `json:"group_name"`
	ExpiresAt time.Time `json:"expires_at"`
}

// ApinodeMigrationSourceKey 含明文 Key，仅用于格式校验和生成 key_hint，禁止序列化或写日志。
type ApinodeMigrationSourceKey struct {
	ID              int64
	Key             string
	Name            string
	Status          string
	ExpiresAt       *time.Time
	GroupID         int64
	GroupName       string
	Platform        string
	HasLimits       bool
	Limits          ApinodeMigrationKeyLimits
	DroppedSettings []string
}

type ApinodeMigrationKeyLimits struct {
	Quota       string `json:"quota"`
	RateLimit5h string `json:"rate_limit_5h"`
	RateLimit1d string `json:"rate_limit_1d"`
	RateLimit7d string `json:"rate_limit_7d"`
}

type ApinodeMigrationPreviewKey struct {
	SourceKeyID     int64                     `json:"source_key_id"`
	Name            string                    `json:"name"`
	KeyHint         string                    `json:"key_hint"`
	GroupName       string                    `json:"group_name"`
	Platform        string                    `json:"platform"`
	Decision        string                    `json:"decision"`
	Reason          string                    `json:"reason"`
	Limits          ApinodeMigrationKeyLimits `json:"limits"`
	DroppedSettings []string                  `json:"dropped_settings"`
}

type ApinodeMigrationPreview struct {
	CoveOneEmail        string                         `json:"coveone_email"`
	ApinodeEmail        string                         `json:"apinode_email"`
	EmailMatches        bool                           `json:"email_matches"`
	PaidUSD             string                         `json:"paid_usd"`
	GiftUSD             string                         `json:"gift_usd"`
	AffiliateUSD        string                         `json:"affiliate_usd"`
	DebtUSD             string                         `json:"debt_usd"`
	FrozenAffiliateUSD  string                         `json:"frozen_affiliate_usd"`
	IsPaidUser          bool                           `json:"is_paid_user"`
	CreditsTotal        string                         `json:"credits_total"`
	Blockers            []string                       `json:"blockers"`
	ActiveSubscriptions []ApinodeMigrationSubscription `json:"active_subscriptions"`
	Keys                []ApinodeMigrationPreviewKey   `json:"keys"`
	PreviewHash         string                         `json:"preview_hash"`
}

type ApinodeMigrationInspectResult struct {
	CoveOneEmail string `json:"coveone_email"`
	// CallbackURL 非空表示已冻结导出，页面应直接回跳 CoveOne。
	CallbackURL string `json:"callback_url"`
}

type ApinodeMigrationConfirmInput struct {
	Intent           string `json:"intent"`
	PreviewHash      string `json:"preview_hash"`
	ClearKeyLimits   bool   `json:"clear_key_limits"`
	AckIrreversible  bool   `json:"ack_irreversible"`
	AckSubscriptions bool   `json:"ack_subscriptions"`
	ConfirmEmail     string `json:"confirm_email"`
}

type ApinodeMigrationConfirmResult struct {
	ExportID    string `json:"export_id"`
	CallbackURL string `json:"callback_url"`
}

// ApinodeMigrationExportKey 是冻结时落库的 Key 判定，不含明文。SkipReason 为空表示导出。
type ApinodeMigrationExportKey struct {
	SourceKeyID   int64  `json:"source_key_id"`
	Name          string `json:"name"`
	KeyHint       string `json:"key_hint"`
	SourceGroupID int64  `json:"source_group_id"`
	Platform      string `json:"platform"`
	SkipReason    string `json:"skip_reason,omitempty"`
	LimitsCleared bool   `json:"limits_cleared"`
}

type ApinodeMigrationOptions struct {
	ClearKeyLimits   bool `json:"clear_key_limits"`
	AckSubscriptions bool `json:"ack_subscriptions"`
}

type ApinodeMigrationExport struct {
	ExportID      string
	ApinodeUserID int64
	ApinodeEmail  string
	CoveOneUserID int64
	CoveOneEmail  string
	Nonce         string
	Status        string
	Estimate      ApinodeMigrationPreview
	Keys          []ApinodeMigrationExportKey
	Options       ApinodeMigrationOptions
	// 以下字段在首次 claim 时定稿。
	PaidUSD    string
	GiftUSD    string
	IsPaidUser bool
	ClaimedAt  time.Time
}

// ApinodeMigrationLiveKey 是 claim 时从 api_keys 实时读取的明文 Key，禁止写日志。
type ApinodeMigrationLiveKey struct {
	Key         string
	Name        string
	Status      string
	ExpiresAt   *time.Time
	IPWhitelist []string
	IPBlacklist []string
}

type ApinodeMigrationRepository interface {
	// FindByIntent 找不到时返回 ErrMigrationExportNotFound。
	FindByIntent(ctx context.Context, nonce string, coveoneUserID int64) (*ApinodeMigrationExport, error)
	Preview(ctx context.Context, userID int64) (*ApinodeMigrationSnapshot, error)
	// Freeze 锁定用户后以最新快照调用 build；build 成功才冻结账号并写入导出记录。
	Freeze(ctx context.Context, userID int64, build func(*ApinodeMigrationSnapshot) (*ApinodeMigrationExport, error)) error
	// Claim 首次调用时定稿金额，之后重放相同结果；返回的明文 Key 以 source_key_id 为键。
	Claim(ctx context.Context, nonce string, coveoneUserID int64, settle time.Duration) (*ApinodeMigrationExport, map[int64]ApinodeMigrationLiveKey, error)
	Complete(ctx context.Context, ack migrationproto.AckRequest) error
}

type migrationAuthCacheInvalidator interface {
	InvalidateAuthCacheByUserIDChecked(ctx context.Context, userID int64) error
}

// ApinodeMigrationService 负责把用户资产一次性导出到 CoveOne。
type ApinodeMigrationService struct {
	repo      ApinodeMigrationRepository
	slots     ConcurrencyCache
	authCache migrationAuthCacheInvalidator
	settings  *SettingService
	now       func() time.Time
}

// NewApinodeMigrationService 直接依赖 ConcurrencyCache：ConcurrencyService 的 Key 并发统计
// 会吞掉 Redis 错误，而迁移必须在无法确认时拒绝放行。
func NewApinodeMigrationService(repo ApinodeMigrationRepository, slots ConcurrencyCache, apiKeyService *APIKeyService, settings *SettingService) *ApinodeMigrationService {
	return &ApinodeMigrationService{
		repo:      repo,
		slots:     slots,
		authCache: apiKeyService,
		settings:  settings,
		now:       time.Now,
	}
}

// Inspect 校验迁移链接；已冻结过的迁移直接给出回跳地址，用户无需再登录。
func (s *ApinodeMigrationService) Inspect(ctx context.Context, token string) (*ApinodeMigrationInspectResult, error) {
	cfg, intent, err := s.verifyIntent(ctx, token)
	if err != nil {
		return nil, err
	}
	result := &ApinodeMigrationInspectResult{CoveOneEmail: intent.CoveOneEmail}
	export, err := s.repo.FindByIntent(ctx, intent.Nonce, intent.CoveOneUserID)
	if errors.Is(err, ErrMigrationExportNotFound) {
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	if result.CallbackURL, err = migrationCallbackURL(cfg, export); err != nil {
		return nil, err
	}
	return result, nil
}

// Preview 返回可迁移资产、阻塞原因和逐个 Key 的判定。
func (s *ApinodeMigrationService) Preview(ctx context.Context, userID int64, token string) (*ApinodeMigrationPreview, error) {
	_, intent, err := s.verifyIntent(ctx, token)
	if err != nil {
		return nil, err
	}
	// 能通过登录校验的用户一定未迁移，已存在的导出必属于其他账号。
	if _, err = s.repo.FindByIntent(ctx, intent.Nonce, intent.CoveOneUserID); err == nil {
		return nil, ErrMigrationTargetTaken
	} else if !errors.Is(err, ErrMigrationExportNotFound) {
		return nil, err
	}
	snapshot, err := s.repo.Preview(ctx, userID)
	if err != nil {
		return nil, err
	}
	preview, err := buildMigrationPreview(intent, snapshot, s.now())
	if err != nil {
		return nil, err
	}
	inflight, err := s.hasInflightRequests(ctx, userID, sourceKeyIDs(snapshot.Keys))
	if err != nil {
		return nil, err
	}
	if inflight {
		preview.Blockers = append(preview.Blockers, MigrationBlockerInflightRequests)
	}
	return preview, nil
}

// Confirm 冻结账号并创建导出记录。冻结不可逆。
func (s *ApinodeMigrationService) Confirm(ctx context.Context, userID int64, input ApinodeMigrationConfirmInput) (*ApinodeMigrationConfirmResult, error) {
	cfg, intent, err := s.verifyIntent(ctx, input.Intent)
	if err != nil {
		return nil, err
	}
	if !input.AckIrreversible {
		return nil, ErrMigrationNotAcknowledged
	}
	snapshot, err := s.repo.Preview(ctx, userID)
	if err != nil {
		return nil, err
	}
	inflight, err := s.hasInflightRequests(ctx, userID, sourceKeyIDs(snapshot.Keys))
	if err != nil {
		return nil, err
	}
	if inflight {
		return nil, migrationBlockedError([]string{MigrationBlockerInflightRequests})
	}

	exportID, err := migrationproto.GenerateExportID()
	if err != nil {
		return nil, err
	}
	var export *ApinodeMigrationExport
	err = s.repo.Freeze(ctx, userID, func(snapshot *ApinodeMigrationSnapshot) (*ApinodeMigrationExport, error) {
		if snapshot.Status == StatusMigrated {
			return nil, ErrUserMigrated
		}
		preview, err := buildMigrationPreview(intent, snapshot, s.now())
		if err != nil {
			return nil, err
		}
		if err := validateMigrationConfirm(input, preview); err != nil {
			return nil, err
		}
		export = &ApinodeMigrationExport{
			ExportID:      exportID,
			ApinodeUserID: userID,
			CoveOneUserID: intent.CoveOneUserID,
			CoveOneEmail:  intent.CoveOneEmail,
			Nonce:         intent.Nonce,
			Estimate:      *preview,
			Keys:          buildMigrationExportKeys(snapshot.Keys, preview.Keys, input.ClearKeyLimits),
			Options:       ApinodeMigrationOptions{ClearKeyLimits: input.ClearKeyLimits, AckSubscriptions: input.AckSubscriptions},
		}
		return export, nil
	})
	if errors.Is(err, ErrUserMigrated) {
		// 重复提交：另一个请求已完成冻结，返回同一份导出。
		existing, findErr := s.repo.FindByIntent(ctx, intent.Nonce, intent.CoveOneUserID)
		if findErr != nil || existing.ApinodeUserID != userID {
			return nil, err
		}
		export = existing
	} else if err != nil {
		return nil, err
	}

	// 触发器已写入失效 outbox 兜底，这里失败不影响结果。
	if err := s.authCache.InvalidateAuthCacheByUserIDChecked(ctx, userID); err != nil {
		logger.FromContext(ctx).Warn("migration auth cache invalidation failed", zap.Int64("user_id", userID), zap.Error(err))
	}
	callbackURL, err := migrationCallbackURL(cfg, export)
	if err != nil {
		return nil, err
	}
	return &ApinodeMigrationConfirmResult{ExportID: export.ExportID, CallbackURL: callbackURL}, nil
}

// Claim 由 CoveOne 服务端调用。返回值含明文 Key，禁止写日志。
func (s *ApinodeMigrationService) Claim(ctx context.Context, req migrationproto.ClaimRequest) (*migrationproto.ClaimResponse, error) {
	cfg, err := s.enabledConfig(ctx)
	if err != nil {
		return nil, err
	}
	export, err := s.repo.FindByIntent(ctx, req.Nonce, req.CoveOneUserID)
	if err != nil {
		return nil, err
	}
	if export.Status == MigrationExportFrozen {
		keyIDs := make([]int64, 0, len(export.Keys))
		for _, key := range export.Keys {
			keyIDs = append(keyIDs, key.SourceKeyID)
		}
		inflight, err := s.hasInflightRequests(ctx, export.ApinodeUserID, keyIDs)
		if err != nil {
			return nil, err
		}
		if inflight {
			return nil, NewMigrationSettlingError(migrationSettlingRetrySeconds)
		}
	}
	export, live, err := s.repo.Claim(ctx, req.Nonce, req.CoveOneUserID, time.Duration(cfg.SettleSeconds)*time.Second)
	if err != nil {
		return nil, err
	}

	resp := &migrationproto.ClaimResponse{
		V:             migrationproto.ProtocolVersion,
		ExportID:      export.ExportID,
		Nonce:         export.Nonce,
		CoveOneUserID: export.CoveOneUserID,
		ApinodeUserID: export.ApinodeUserID,
		ApinodeEmail:  export.ApinodeEmail,
		PaidUSD:       export.PaidUSD,
		GiftUSD:       export.GiftUSD,
		IsPaidUser:    export.IsPaidUser,
		ClaimedAt:     export.ClaimedAt.UTC(),
		Keys:          []migrationproto.ClaimKey{},
		SkippedKeys:   []migrationproto.SkippedKey{},
	}
	for _, key := range export.Keys {
		current, exists := live[key.SourceKeyID]
		reason := key.SkipReason
		if reason == "" && (!exists || current.Status == StatusAPIKeyDisabled) {
			// 冻结后被管理员停用或删除的 Key 不再导出。
			reason = migrationproto.SkipInactive
		}
		if reason != "" {
			resp.SkippedKeys = append(resp.SkippedKeys, migrationproto.SkippedKey{
				SourceKeyID: key.SourceKeyID, Name: key.Name, KeyHint: key.KeyHint, Reason: reason,
			})
			continue
		}
		resp.Keys = append(resp.Keys, migrationproto.ClaimKey{
			SourceKeyID:   key.SourceKeyID,
			Key:           current.Key,
			Name:          current.Name,
			SourceGroupID: key.SourceGroupID,
			Platform:      key.Platform,
			ExpiresAt:     current.ExpiresAt,
			IPWhitelist:   nonNilStrings(current.IPWhitelist),
			IPBlacklist:   nonNilStrings(current.IPBlacklist),
			LimitsCleared: key.LimitsCleared,
		})
	}
	return resp, nil
}

// Ack 标记迁移完成，此后不再返回明文 Key。重复 ack 幂等。
func (s *ApinodeMigrationService) Ack(ctx context.Context, req migrationproto.AckRequest) (*migrationproto.AckResponse, error) {
	if _, err := s.enabledConfig(ctx); err != nil {
		return nil, err
	}
	if req.Status != MigrationExportCompleted || req.ImportedKeys < 0 || req.SkippedKeys < 0 {
		return nil, ErrMigrationInvalidAck
	}
	if err := s.repo.Complete(ctx, req); err != nil {
		return nil, err
	}
	return &migrationproto.AckResponse{ExportID: req.ExportID, Status: MigrationExportCompleted}, nil
}

// NewMigrationSettlingError 附带建议的重试秒数。
func NewMigrationSettlingError(retryAfterSeconds int) error {
	return ErrMigrationSettling.WithMetadata(map[string]string{"retry_after": strconv.Itoa(max(retryAfterSeconds, 1))})
}

// enabledConfig 返回当前配置；未启用时返回 ErrMigrationDisabled。
func (s *ApinodeMigrationService) enabledConfig(ctx context.Context) (config.CoveOneMigrationConfig, error) {
	cfg, err := s.settings.GetCoveOneMigrationConfig(ctx)
	if err == nil && !cfg.Enabled {
		err = ErrMigrationDisabled
	}
	return cfg, err
}

// verifyIntent 同时返回验签所用的配置，供同一请求签发回跳地址，避免中途变更造成前后不一致。
func (s *ApinodeMigrationService) verifyIntent(ctx context.Context, token string) (config.CoveOneMigrationConfig, migrationproto.IntentPayload, error) {
	cfg, err := s.enabledConfig(ctx)
	if err != nil {
		return cfg, migrationproto.IntentPayload{}, err
	}
	intent, err := migrationproto.VerifyIntent(cfg.SharedSecret, token, s.now())
	if errors.Is(err, migrationproto.ErrIntentExpired) {
		return cfg, intent, ErrMigrationIntentExpired
	}
	if err != nil {
		return cfg, intent, ErrMigrationInvalidIntent.WithCause(err)
	}
	return cfg, intent, nil
}

func migrationCallbackURL(cfg config.CoveOneMigrationConfig, export *ApinodeMigrationExport) (string, error) {
	callback, err := url.Parse(cfg.CallbackURL)
	if err != nil {
		return "", fmt.Errorf("parse migration callback url: %w", err)
	}
	query := callback.Query()
	query.Set("export_id", export.ExportID)
	query.Set("sig", migrationproto.SignCallback(cfg.SharedSecret, export.ExportID, export.Nonce, export.CoveOneUserID))
	callback.RawQuery = query.Encode()
	return callback.String(), nil
}

// hasInflightRequests 在 Redis 不可用时返回 ErrMigrationUnavailable，绝不当作空闲。
func (s *ApinodeMigrationService) hasInflightRequests(ctx context.Context, userID int64, keyIDs []int64) (bool, error) {
	keySlots, ok := s.slots.(APIKeyConcurrencyCache)
	if !ok {
		return false, ErrMigrationUnavailable
	}
	users, err := s.slots.GetUsersLoadBatch(ctx, []UserWithConcurrency{{ID: userID}})
	if err != nil {
		return false, ErrMigrationUnavailable.WithCause(err)
	}
	if load := users[userID]; load != nil && load.CurrentConcurrency+load.WaitingCount > 0 {
		return true, nil
	}
	counts, err := keySlots.GetAPIKeyConcurrencyBatch(ctx, keyIDs)
	if err != nil {
		return false, ErrMigrationUnavailable.WithCause(err)
	}
	for _, count := range counts {
		if count > 0 {
			return true, nil
		}
	}
	return false, nil
}

func buildMigrationPreview(intent migrationproto.IntentPayload, snapshot *ApinodeMigrationSnapshot, now time.Time) (*ApinodeMigrationPreview, error) {
	total, err := migrationCreditsTotal(snapshot.PaidUSD, snapshot.GiftUSD, snapshot.AffiliateUSD)
	if err != nil {
		return nil, err
	}
	preview := &ApinodeMigrationPreview{
		CoveOneEmail:        intent.CoveOneEmail,
		ApinodeEmail:        snapshot.Email,
		EmailMatches:        sameMigrationEmail(intent.CoveOneEmail, snapshot.Email),
		PaidUSD:             snapshot.PaidUSD,
		GiftUSD:             snapshot.GiftUSD,
		AffiliateUSD:        snapshot.AffiliateUSD,
		DebtUSD:             snapshot.DebtUSD,
		FrozenAffiliateUSD:  snapshot.FrozenAffiliateUSD,
		IsPaidUser:          snapshot.IsPaidUser,
		CreditsTotal:        total,
		ActiveSubscriptions: append([]ApinodeMigrationSubscription{}, snapshot.Subscriptions...),
		Keys:                make([]ApinodeMigrationPreviewKey, 0, len(snapshot.Keys)),
	}
	for _, key := range snapshot.Keys {
		decision, reason := classifyMigrationKey(key, intent, now)
		preview.Keys = append(preview.Keys, ApinodeMigrationPreviewKey{
			SourceKeyID:     key.ID,
			Name:            key.Name,
			KeyHint:         migrationproto.MaskAPIKeyHint(key.Key),
			GroupName:       key.GroupName,
			Platform:        key.Platform,
			Decision:        decision,
			Reason:          reason,
			Limits:          key.Limits,
			DroppedSettings: nonNilStrings(key.DroppedSettings),
		})
	}
	if preview.PreviewHash, err = migrationPreviewHash(intent, preview); err != nil {
		return nil, err
	}
	// 阻塞原因单独校验，不参与 hash。
	preview.Blockers = migrationBlockers(snapshot)
	return preview, nil
}

func migrationBlockers(snapshot *ApinodeMigrationSnapshot) []string {
	blockers := []string{}
	if snapshot.Role != RoleUser {
		blockers = append(blockers, MigrationBlockerNotRegularUser)
	}
	if snapshot.HasFrozenBalance {
		blockers = append(blockers, MigrationBlockerFrozenBalance)
	}
	if snapshot.HasPendingPayment {
		blockers = append(blockers, MigrationBlockerPendingPayment)
	}
	if snapshot.HasOutstandingAutoCredit {
		blockers = append(blockers, MigrationBlockerOutstandingAutoCredit)
	}
	return blockers
}

func migrationBlockedError(blockers []string) error {
	return infraerrors.Conflict(blockers[0], "当前账号暂时不能迁移，请处理后重试").
		WithMetadata(map[string]string{"blockers": strings.Join(blockers, ",")})
}

func validateMigrationConfirm(input ApinodeMigrationConfirmInput, preview *ApinodeMigrationPreview) error {
	if len(preview.Blockers) > 0 {
		return migrationBlockedError(preview.Blockers)
	}
	if input.PreviewHash != preview.PreviewHash {
		return ErrMigrationPreviewStale
	}
	if len(preview.ActiveSubscriptions) > 0 && !input.AckSubscriptions {
		return ErrMigrationNotAcknowledged
	}
	// 两边邮箱不同时必须手动输入目标邮箱，防止钓鱼链接把资产转给他人。
	if !preview.EmailMatches && !sameMigrationEmail(input.ConfirmEmail, preview.CoveOneEmail) {
		return ErrMigrationEmailMismatch
	}
	return nil
}

// classifyMigrationKey 判定 Key 能否导入。额度用尽的 Key 视为带限额，而非已停用。
// 当 CoveOne 未下发分组映射（intent.Groups 与 DefaultPlatform 均为空）时，跳过分组和平台限制，
// 由用户在 CoveOne 侧自行选择要绑定的分组。
func classifyMigrationKey(key ApinodeMigrationSourceKey, intent migrationproto.IntentPayload, now time.Time) (decision, reason string) {
	switch {
	case key.Status == StatusAPIKeyExpired || (key.ExpiresAt != nil && !now.Before(*key.ExpiresAt)):
		return MigrationKeySkip, migrationproto.SkipExpired
	case key.Status != StatusAPIKeyActive && key.Status != StatusAPIKeyQuotaExhausted:
		return MigrationKeySkip, migrationproto.SkipInactive
	case validateCustomAPIKey(key.Key) != nil:
		return MigrationKeySkip, migrationproto.SkipInvalidFormat
	}
	if len(intent.Groups) > 0 || intent.DefaultPlatform != "" {
		if key.GroupID <= 0 {
			return MigrationKeySkip, migrationproto.SkipNoGroup
		}
		switch key.Platform {
		case PlatformOpenAI, PlatformAnthropic, PlatformGemini:
		default:
			return MigrationKeySkip, migrationproto.SkipPlatformUnsupported
		}
		target, mapped := intent.Groups[strconv.FormatInt(key.GroupID, 10)]
		if !mapped {
			target = intent.DefaultPlatform
		}
		switch {
		case target == "":
			return MigrationKeySkip, migrationproto.SkipGroupUnmapped
		case target != key.Platform:
			return MigrationKeySkip, migrationproto.SkipPlatformMismatch
		}
	}
	if key.HasLimits {
		return MigrationKeyNeedsLimitClear, migrationproto.SkipHasLimits
	}
	return MigrationKeyImport, ""
}

// buildMigrationExportKeys 依据用户是否同意清除限额得出最终判定；两个切片一一对应。
func buildMigrationExportKeys(source []ApinodeMigrationSourceKey, preview []ApinodeMigrationPreviewKey, clearLimits bool) []ApinodeMigrationExportKey {
	keys := make([]ApinodeMigrationExportKey, 0, len(preview))
	for i, key := range preview {
		exported := ApinodeMigrationExportKey{
			SourceKeyID:   key.SourceKeyID,
			Name:          key.Name,
			KeyHint:       key.KeyHint,
			SourceGroupID: source[i].GroupID,
			Platform:      key.Platform,
			SkipReason:    key.Reason,
		}
		if key.Decision == MigrationKeyNeedsLimitClear && clearLimits {
			exported.SkipReason = ""
			exported.LimitsCleared = true
		}
		keys = append(keys, exported)
	}
	return keys
}

// migrationPreviewHash 覆盖迁移目标与全部展示内容；intent 的签发时间不参与，重新发起后仍可确认。
func migrationPreviewHash(intent migrationproto.IntentPayload, preview *ApinodeMigrationPreview) (string, error) {
	intent.IssuedAt, intent.ExpiresAt = 0, 0
	raw, err := json.Marshal(struct {
		Intent  migrationproto.IntentPayload `json:"intent"`
		Preview *ApinodeMigrationPreview     `json:"preview"`
	}{intent, preview})
	if err != nil {
		return "", fmt.Errorf("marshal migration preview: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// migrationCreditsTotal 按 1 USD = 100 Credits 求和，全程整数运算，保留 6 位小数。
func migrationCreditsTotal(amounts ...string) (string, error) {
	const microcreditsPerCredit = 1_000_000
	var total int64
	for _, amount := range amounts {
		micro, err := migrationproto.ParseUSDToMicrocredits(amount)
		if err != nil {
			return "", err
		}
		total += micro
	}
	return fmt.Sprintf("%d.%06d", total/microcreditsPerCredit, total%microcreditsPerCredit), nil
}

func sameMigrationEmail(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func sourceKeyIDs(keys []ApinodeMigrationSourceKey) []int64 {
	ids := make([]int64, 0, len(keys))
	for _, key := range keys {
		ids = append(ids, key.ID)
	}
	return ids
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
