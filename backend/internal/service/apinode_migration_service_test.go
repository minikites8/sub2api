//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/migrationproto"
	"github.com/stretchr/testify/require"
)

const (
	migrationTestSecret = "migration-v1-test-secret-0123456789abcdef"
	migrationTestNonce  = "00112233445566778899aabbccddeeff"
	migrationTestKey    = "sk-0123456789abcdef0123456789abcdef"
)

var migrationTestNow = time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)

type migrationRepoStub struct {
	snapshot *ApinodeMigrationSnapshot
	export   *ApinodeMigrationExport
	live     map[int64]ApinodeMigrationLiveKey
	claimErr error
	freezes  int
	claims   int
	acks     []migrationproto.AckRequest
}

func (r *migrationRepoStub) FindByIntent(_ context.Context, nonce string, coveoneUserID int64) (*ApinodeMigrationExport, error) {
	if r.export == nil || r.export.Nonce != nonce || r.export.CoveOneUserID != coveoneUserID {
		return nil, ErrMigrationExportNotFound
	}
	return r.export, nil
}

func (r *migrationRepoStub) Preview(context.Context, int64) (*ApinodeMigrationSnapshot, error) {
	return r.snapshot, nil
}

func (r *migrationRepoStub) Freeze(_ context.Context, _ int64, build func(*ApinodeMigrationSnapshot) (*ApinodeMigrationExport, error)) error {
	export, err := build(r.snapshot)
	if err != nil {
		return err
	}
	export.Status = MigrationExportFrozen
	r.export = export
	r.snapshot.Status = StatusMigrated
	r.freezes++
	return nil
}

func (r *migrationRepoStub) Claim(context.Context, string, int64, time.Duration) (*ApinodeMigrationExport, map[int64]ApinodeMigrationLiveKey, error) {
	r.claims++
	return r.export, r.live, r.claimErr
}

func (r *migrationRepoStub) Complete(_ context.Context, ack migrationproto.AckRequest) error {
	r.acks = append(r.acks, ack)
	return nil
}

type migrationSlotStub struct {
	ConcurrencyCache
	APIKeyConcurrencyCache
	user int
	keys map[int64]int
	err  error
}

func (s *migrationSlotStub) GetUsersLoadBatch(_ context.Context, users []UserWithConcurrency) (map[int64]*UserLoadInfo, error) {
	return map[int64]*UserLoadInfo{users[0].ID: {CurrentConcurrency: s.user}}, nil
}

func (s *migrationSlotStub) GetAPIKeyConcurrencyBatch(context.Context, []int64) (map[int64]int, error) {
	return s.keys, s.err
}

type migrationAuthCacheStub struct {
	calls int
	err   error
}

func (s *migrationAuthCacheStub) InvalidateAuthCacheByUserIDChecked(context.Context, int64) error {
	s.calls++
	return s.err
}

func migrationTestSnapshot() *ApinodeMigrationSnapshot {
	return &ApinodeMigrationSnapshot{
		Email: "u@example.com", Role: RoleUser, Status: StatusActive,
		PaidUSD: "12.34567890", GiftUSD: "0.50000000", DebtUSD: "0.00000000",
		AffiliateUSD: "0.50000000", FrozenAffiliateUSD: "0.00000000", IsPaidUser: true,
		Keys: []ApinodeMigrationSourceKey{
			{ID: 55, Key: migrationTestKey, Name: "prod", Status: StatusAPIKeyActive, GroupID: 3, Platform: PlatformOpenAI},
			{ID: 56, Key: migrationTestKey, Name: "limited", Status: StatusAPIKeyQuotaExhausted, GroupID: 3, Platform: PlatformOpenAI, HasLimits: true},
		},
	}
}

func newMigrationTestService(repo *migrationRepoStub, slots *migrationSlotStub) (*ApinodeMigrationService, *migrationAuthCacheStub) {
	authCache := &migrationAuthCacheStub{}
	return &ApinodeMigrationService{
		repo: repo, slots: slots, authCache: authCache,
		settings: NewSettingService(&contentModerationTestSettingRepo{}, &config.Config{CoveOneMigration: config.CoveOneMigrationConfig{
			Enabled: true, SharedSecret: migrationTestSecret, SettleSeconds: 10,
			CallbackURL: "https://coveone.example.com/migrate/apinode/callback",
			APIBaseURL:  "https://api.coveone.example.com",
		}, JWT: config.JWTConfig{Secret: strings.Repeat("j", 32)}}),
		now: func() time.Time { return migrationTestNow },
	}, authCache
}

func migrationTestIntent(t *testing.T, mutate func(*migrationproto.IntentPayload)) string {
	t.Helper()
	payload := migrationproto.IntentPayload{
		V: migrationproto.ProtocolVersion, CoveOneUserID: 42, CoveOneEmail: "U@example.com", Nonce: migrationTestNonce,
		IssuedAt: migrationTestNow.Unix(), ExpiresAt: migrationTestNow.Add(migrationproto.DefaultIntentTTL).Unix(),
		Groups: map[string]string{"3": PlatformOpenAI},
	}
	if mutate != nil {
		mutate(&payload)
	}
	token, err := migrationproto.SignIntent(migrationTestSecret, payload)
	require.NoError(t, err)
	return token
}

func migrationTestCallback() string {
	return "https://coveone.example.com/migrate/apinode/callback?export_id="
}

func TestMigrationInspect(t *testing.T) {
	repo := &migrationRepoStub{}
	svc, _ := newMigrationTestService(repo, &migrationSlotStub{})
	ctx := context.Background()

	result, err := svc.Inspect(ctx, migrationTestIntent(t, nil))
	require.NoError(t, err)
	require.Equal(t, "U@example.com", result.CoveOneEmail)
	require.Empty(t, result.CallbackURL)

	// 已冻结的迁移可凭同一 nonce 直接恢复。
	repo.export = &ApinodeMigrationExport{ExportID: "mig_" + migrationTestNonce, Nonce: migrationTestNonce, CoveOneUserID: 42}
	result, err = svc.Inspect(ctx, migrationTestIntent(t, nil))
	require.NoError(t, err)
	sig := migrationproto.SignCallback(migrationTestSecret, repo.export.ExportID, migrationTestNonce, 42)
	require.Equal(t, migrationTestCallback()+repo.export.ExportID+"&sig="+sig, result.CallbackURL)

	_, err = svc.Inspect(ctx, migrationTestIntent(t, nil)+"0")
	require.ErrorIs(t, err, ErrMigrationInvalidIntent)

	expired := migrationTestIntent(t, func(p *migrationproto.IntentPayload) {
		p.IssuedAt -= 3600
		p.ExpiresAt = migrationTestNow.Unix()
	})
	_, err = svc.Inspect(ctx, expired)
	require.ErrorIs(t, err, ErrMigrationIntentExpired)

	// 在管理后台关闭和重新开启后立即生效。
	input := migrationSettingsTestInput()
	input.Enabled = false
	_, err = svc.settings.UpdateCoveOneMigrationSettings(ctx, input)
	require.NoError(t, err)
	_, err = svc.Inspect(ctx, migrationTestIntent(t, nil))
	require.ErrorIs(t, err, ErrMigrationDisabled)
	_, err = svc.Claim(ctx, migrationproto.ClaimRequest{Nonce: migrationTestNonce, CoveOneUserID: 42})
	require.ErrorIs(t, err, ErrMigrationDisabled)
	_, err = svc.Ack(ctx, migrationproto.AckRequest{Status: MigrationExportCompleted})
	require.ErrorIs(t, err, ErrMigrationDisabled)

	input.Enabled = true
	input.CallbackURL = "https://new.coveone.example.com/callback"
	_, err = svc.settings.UpdateCoveOneMigrationSettings(ctx, input)
	require.NoError(t, err)
	result, err = svc.Inspect(ctx, migrationTestIntent(t, nil))
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(result.CallbackURL, input.CallbackURL+"?export_id="))
}

func TestMigrationPreview(t *testing.T) {
	repo := &migrationRepoStub{snapshot: migrationTestSnapshot()}
	slots := &migrationSlotStub{}
	svc, _ := newMigrationTestService(repo, slots)
	ctx := context.Background()

	preview, err := svc.Preview(ctx, 1001, migrationTestIntent(t, nil))
	require.NoError(t, err)
	require.Equal(t, "1334.567890", preview.CreditsTotal)
	require.True(t, preview.IsPaidUser)
	require.True(t, preview.EmailMatches)
	require.Empty(t, preview.Blockers)
	require.Equal(t, MigrationKeyImport, preview.Keys[0].Decision)
	require.Equal(t, MigrationKeyNeedsLimitClear, preview.Keys[1].Decision)
	raw, err := json.Marshal(preview)
	require.NoError(t, err)
	require.NotContains(t, string(raw), migrationTestKey)
	require.Contains(t, string(raw), `"blockers":[]`)
	require.Contains(t, string(raw), `"active_subscriptions":[]`)

	// 重新发起只刷新签发时间，hash 不变；目标账号变化则失效。
	reissued, err := svc.Preview(ctx, 1001, migrationTestIntent(t, func(p *migrationproto.IntentPayload) { p.ExpiresAt++ }))
	require.NoError(t, err)
	require.Equal(t, preview.PreviewHash, reissued.PreviewHash)
	other, err := svc.Preview(ctx, 1001, migrationTestIntent(t, func(p *migrationproto.IntentPayload) { p.CoveOneUserID = 43 }))
	require.NoError(t, err)
	require.NotEqual(t, preview.PreviewHash, other.PreviewHash)

	repo.snapshot.Role = RoleAdmin
	repo.snapshot.HasFrozenBalance = true
	repo.snapshot.HasPendingPayment = true
	repo.snapshot.HasOutstandingAutoCredit = true
	slots.keys = map[int64]int{55: 1}
	preview, err = svc.Preview(ctx, 1001, migrationTestIntent(t, nil))
	require.NoError(t, err)
	require.Equal(t, []string{
		MigrationBlockerNotRegularUser, MigrationBlockerFrozenBalance, MigrationBlockerPendingPayment,
		MigrationBlockerOutstandingAutoCredit, MigrationBlockerInflightRequests,
	}, preview.Blockers)

	repo.export = &ApinodeMigrationExport{Nonce: migrationTestNonce, CoveOneUserID: 42, ApinodeUserID: 9}
	_, err = svc.Preview(ctx, 1001, migrationTestIntent(t, nil))
	require.ErrorIs(t, err, ErrMigrationTargetTaken)
}

func TestMigrationClassifyKey(t *testing.T) {
	past, future := migrationTestNow.Add(-time.Second), migrationTestNow.Add(time.Hour)
	tests := []struct {
		name            string
		mutate          func(*ApinodeMigrationSourceKey)
		defaultPlatform string
		decision        string
		reason          string
	}{
		{"可导入", func(*ApinodeMigrationSourceKey) {}, "", MigrationKeyImport, ""},
		{"未到期", func(k *ApinodeMigrationSourceKey) { k.ExpiresAt = &future }, "", MigrationKeyImport, ""},
		{"已到期", func(k *ApinodeMigrationSourceKey) { k.ExpiresAt = &past }, "", MigrationKeySkip, migrationproto.SkipExpired},
		{"到期状态", func(k *ApinodeMigrationSourceKey) { k.Status = StatusAPIKeyExpired }, "", MigrationKeySkip, migrationproto.SkipExpired},
		{"停用", func(k *ApinodeMigrationSourceKey) { k.Status = StatusAPIKeyDisabled }, "", MigrationKeySkip, migrationproto.SkipInactive},
		{"格式非法", func(k *ApinodeMigrationSourceKey) { k.Key = "short" }, "", MigrationKeySkip, migrationproto.SkipInvalidFormat},
		{"无分组", func(k *ApinodeMigrationSourceKey) { k.GroupID = 0 }, "", MigrationKeySkip, migrationproto.SkipNoGroup},
		{"平台不支持", func(k *ApinodeMigrationSourceKey) { k.Platform = PlatformKiro }, "", MigrationKeySkip, migrationproto.SkipPlatformUnsupported},
		{"映射平台不符", func(k *ApinodeMigrationSourceKey) { k.Platform = PlatformGemini }, "", MigrationKeySkip, migrationproto.SkipPlatformMismatch},
		{"未映射", func(k *ApinodeMigrationSourceKey) { k.GroupID = 9 }, "", MigrationKeySkip, migrationproto.SkipGroupUnmapped},
		{"默认分组同平台", func(k *ApinodeMigrationSourceKey) { k.GroupID = 9 }, PlatformOpenAI, MigrationKeyImport, ""},
		{"默认分组异平台", func(k *ApinodeMigrationSourceKey) { k.GroupID = 9 }, PlatformAnthropic, MigrationKeySkip, migrationproto.SkipPlatformMismatch},
		{"带限额", func(k *ApinodeMigrationSourceKey) { k.HasLimits = true }, "", MigrationKeyNeedsLimitClear, migrationproto.SkipHasLimits},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key := migrationTestSnapshot().Keys[0]
			tt.mutate(&key)
			intent := migrationproto.IntentPayload{Groups: map[string]string{"3": PlatformOpenAI}, DefaultPlatform: tt.defaultPlatform}
			decision, reason := classifyMigrationKey(key, intent, migrationTestNow)
			require.Equal(t, tt.decision, decision)
			require.Equal(t, tt.reason, reason)
		})
	}

	// 未下发分组映射时，不因分组或平台跳过，由用户在 CoveOne 侧自行选择分组。
	unmappedIntent := migrationproto.IntentPayload{Groups: map[string]string{}}
	for _, tt := range []struct {
		name     string
		mutate   func(*ApinodeMigrationSourceKey)
		decision string
		reason   string
	}{
		{"无映射-无分组也可导入", func(k *ApinodeMigrationSourceKey) { k.GroupID = 0; k.Platform = "" }, MigrationKeyImport, ""},
		{"无映射-其他平台也可导入", func(k *ApinodeMigrationSourceKey) { k.GroupID = 99; k.Platform = PlatformKiro }, MigrationKeyImport, ""},
		{"无映射-带限额仍需确认清除", func(k *ApinodeMigrationSourceKey) { k.GroupID = 99; k.HasLimits = true }, MigrationKeyNeedsLimitClear, migrationproto.SkipHasLimits},
		{"无映射-已停用仍跳过", func(k *ApinodeMigrationSourceKey) { k.Status = StatusAPIKeyDisabled }, MigrationKeySkip, migrationproto.SkipInactive},
		{"无映射-已过期仍跳过", func(k *ApinodeMigrationSourceKey) { k.ExpiresAt = &past }, MigrationKeySkip, migrationproto.SkipExpired},
		{"无映射-格式非法仍跳过", func(k *ApinodeMigrationSourceKey) { k.Key = "short" }, MigrationKeySkip, migrationproto.SkipInvalidFormat},
	} {
		t.Run(tt.name, func(t *testing.T) {
			key := migrationTestSnapshot().Keys[0]
			tt.mutate(&key)
			decision, reason := classifyMigrationKey(key, unmappedIntent, migrationTestNow)
			require.Equal(t, tt.decision, decision)
			require.Equal(t, tt.reason, reason)
		})
	}
}

func TestMigrationConfirmFreezesOnce(t *testing.T) {
	for _, clearLimits := range []bool{false, true} {
		repo := &migrationRepoStub{snapshot: migrationTestSnapshot()}
		svc, authCache := newMigrationTestService(repo, &migrationSlotStub{})
		authCache.err = errors.New("redis down") // 由 outbox 兜底，不影响结果
		ctx := context.Background()
		intent := migrationTestIntent(t, nil)
		preview, err := svc.Preview(ctx, 1001, intent)
		require.NoError(t, err)

		input := ApinodeMigrationConfirmInput{Intent: intent, PreviewHash: preview.PreviewHash, AckIrreversible: true, ClearKeyLimits: clearLimits}
		result, err := svc.Confirm(ctx, 1001, input)
		require.NoError(t, err)
		require.True(t, strings.HasPrefix(result.CallbackURL, migrationTestCallback()+result.ExportID))
		require.Equal(t, 1, authCache.calls)
		require.Empty(t, repo.export.Keys[0].SkipReason)
		require.False(t, repo.export.Keys[0].LimitsCleared)
		require.Equal(t, clearLimits, repo.export.Keys[1].LimitsCleared)
		require.Equal(t, clearLimits, repo.export.Keys[1].SkipReason == "")

		// 重复提交返回同一份导出。
		again, err := svc.Confirm(ctx, 1001, input)
		require.NoError(t, err)
		require.Equal(t, result, again)
		require.Equal(t, 1, repo.freezes)

		// 已迁移账号不能再迁往另一个 CoveOne 账号。
		input.Intent = migrationTestIntent(t, func(p *migrationproto.IntentPayload) { p.CoveOneUserID = 43 })
		_, err = svc.Confirm(ctx, 1001, input)
		require.ErrorIs(t, err, ErrUserMigrated)
	}
}

func TestMigrationConfirmRejects(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(*migrationRepoStub, *migrationSlotStub, *ApinodeMigrationConfirmInput)
		reason string
	}{
		{"未确认不可逆", func(_ *migrationRepoStub, _ *migrationSlotStub, in *ApinodeMigrationConfirmInput) {
			in.AckIrreversible = false
		}, ErrMigrationNotAcknowledged.Reason},
		{"预览过期", func(r *migrationRepoStub, _ *migrationSlotStub, _ *ApinodeMigrationConfirmInput) {
			r.snapshot.PaidUSD = "12.34567889"
		}, ErrMigrationPreviewStale.Reason},
		{"存在阻塞原因", func(r *migrationRepoStub, _ *migrationSlotStub, _ *ApinodeMigrationConfirmInput) {
			r.snapshot.HasPendingPayment = true
		}, MigrationBlockerPendingPayment},
		{"用户仍有并发", func(_ *migrationRepoStub, s *migrationSlotStub, _ *ApinodeMigrationConfirmInput) { s.user = 1 }, MigrationBlockerInflightRequests},
		{"Key 仍有并发", func(_ *migrationRepoStub, s *migrationSlotStub, _ *ApinodeMigrationConfirmInput) {
			s.keys = map[int64]int{56: 1}
		}, MigrationBlockerInflightRequests},
		{"Redis 不可用", func(_ *migrationRepoStub, s *migrationSlotStub, _ *ApinodeMigrationConfirmInput) {
			s.err = errors.New("redis down")
		}, ErrMigrationUnavailable.Reason},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo, slots := &migrationRepoStub{snapshot: migrationTestSnapshot()}, &migrationSlotStub{}
			svc, _ := newMigrationTestService(repo, slots)
			intent := migrationTestIntent(t, nil)
			preview, err := svc.Preview(context.Background(), 1001, intent)
			require.NoError(t, err)
			input := ApinodeMigrationConfirmInput{Intent: intent, PreviewHash: preview.PreviewHash, AckIrreversible: true}
			tt.setup(repo, slots, &input)
			_, err = svc.Confirm(context.Background(), 1001, input)
			require.Equal(t, tt.reason, infraerrors.Reason(err))
			require.Zero(t, repo.freezes)
		})
	}
}

func TestMigrationConfirmRequiresEmailAndSubscriptionAck(t *testing.T) {
	snapshot := migrationTestSnapshot()
	snapshot.Email = "old@example.com"
	snapshot.Subscriptions = []ApinodeMigrationSubscription{{GroupName: "Pro", ExpiresAt: migrationTestNow.Add(time.Hour)}}
	repo := &migrationRepoStub{snapshot: snapshot}
	svc, _ := newMigrationTestService(repo, &migrationSlotStub{})
	ctx := context.Background()
	intent := migrationTestIntent(t, nil)
	preview, err := svc.Preview(ctx, 1001, intent)
	require.NoError(t, err)
	require.False(t, preview.EmailMatches)

	input := ApinodeMigrationConfirmInput{Intent: intent, PreviewHash: preview.PreviewHash, AckIrreversible: true}
	_, err = svc.Confirm(ctx, 1001, input)
	require.ErrorIs(t, err, ErrMigrationNotAcknowledged)

	input.AckSubscriptions = true
	input.ConfirmEmail = "old@example.com"
	_, err = svc.Confirm(ctx, 1001, input)
	require.ErrorIs(t, err, ErrMigrationEmailMismatch)

	input.ConfirmEmail = " u@example.com "
	_, err = svc.Confirm(ctx, 1001, input)
	require.NoError(t, err)
}

func TestMigrationClaim(t *testing.T) {
	repo := &migrationRepoStub{
		export: &ApinodeMigrationExport{
			ExportID: "mig_" + migrationTestNonce, ApinodeUserID: 1001, ApinodeEmail: "old@example.com",
			CoveOneUserID: 42, Nonce: migrationTestNonce, Status: MigrationExportFrozen,
			PaidUSD: "12.34567890", GiftUSD: "1.00000000", IsPaidUser: true, ClaimedAt: migrationTestNow,
			Keys: []ApinodeMigrationExportKey{
				{SourceKeyID: 55, Name: "prod", SourceGroupID: 3, Platform: PlatformOpenAI, LimitsCleared: true},
				{SourceKeyID: 56, Name: "old", KeyHint: "sk-a…9f2c", SkipReason: migrationproto.SkipGroupUnmapped},
				{SourceKeyID: 57, Name: "disabled"},
				{SourceKeyID: 58, Name: "deleted"},
			},
		},
		live: map[int64]ApinodeMigrationLiveKey{
			55: {Key: migrationTestKey, Name: "prod", Status: StatusAPIKeyActive},
			57: {Key: migrationTestKey, Name: "disabled", Status: StatusAPIKeyDisabled},
		},
	}
	slots := &migrationSlotStub{user: 1}
	svc, _ := newMigrationTestService(repo, slots)
	ctx := context.Background()
	req := migrationproto.ClaimRequest{Nonce: migrationTestNonce, CoveOneUserID: 42}

	_, err := svc.Claim(ctx, req)
	require.ErrorIs(t, err, ErrMigrationSettling)
	require.NotEmpty(t, infraerrors.FromError(err).Metadata["retry_after"])
	require.Zero(t, repo.claims)

	slots.user = 0
	resp, err := svc.Claim(ctx, req)
	require.NoError(t, err)
	require.Equal(t, "12.34567890", resp.PaidUSD)
	require.Equal(t, "1.00000000", resp.GiftUSD)
	require.True(t, resp.IsPaidUser)
	require.Equal(t, []migrationproto.ClaimKey{{
		SourceKeyID: 55, Key: migrationTestKey, Name: "prod", SourceGroupID: 3, Platform: PlatformOpenAI,
		IPWhitelist: []string{}, IPBlacklist: []string{}, LimitsCleared: true,
	}}, resp.Keys)
	require.Equal(t, []migrationproto.SkippedKey{
		{SourceKeyID: 56, Name: "old", KeyHint: "sk-a…9f2c", Reason: migrationproto.SkipGroupUnmapped},
		{SourceKeyID: 57, Name: "disabled", Reason: migrationproto.SkipInactive},
		{SourceKeyID: 58, Name: "deleted", Reason: migrationproto.SkipInactive},
	}, resp.SkippedKeys)

	repo.claimErr = ErrMigrationAlreadyCompleted
	_, err = svc.Claim(ctx, req)
	require.ErrorIs(t, err, ErrMigrationAlreadyCompleted)

	_, err = svc.Claim(ctx, migrationproto.ClaimRequest{Nonce: migrationTestNonce, CoveOneUserID: 43})
	require.ErrorIs(t, err, ErrMigrationExportNotFound)
}

func TestMigrationAck(t *testing.T) {
	repo := &migrationRepoStub{}
	svc, _ := newMigrationTestService(repo, &migrationSlotStub{})
	ack := migrationproto.AckRequest{ExportID: "mig_" + migrationTestNonce, CoveOneUserID: 42, Status: "completed", ImportedKeys: 3}
	resp, err := svc.Ack(context.Background(), ack)
	require.NoError(t, err)
	require.Equal(t, &migrationproto.AckResponse{ExportID: ack.ExportID, Status: "completed"}, resp)
	require.Equal(t, []migrationproto.AckRequest{ack}, repo.acks)

	ack.Status = "claimed"
	_, err = svc.Ack(context.Background(), ack)
	require.ErrorIs(t, err, ErrMigrationInvalidAck)
}

func TestMigrationInactiveUserError(t *testing.T) {
	svc := &AuthService{settingService: NewSettingService(&contentModerationTestSettingRepo{}, &config.Config{
		CoveOneMigration: config.CoveOneMigrationConfig{APIBaseURL: "https://api.coveone.example.com"},
	})}
	err := svc.InactiveUserError(&User{Status: StatusMigrated})
	require.ErrorIs(t, err, ErrUserMigrated)
	require.Contains(t, infraerrors.Message(err), "https://api.coveone.example.com")
	require.Equal(t, "https://api.coveone.example.com", infraerrors.FromError(err).Metadata[UserMigratedBaseURLKey])
	require.Equal(t, error(ErrUserNotActive), svc.InactiveUserError(&User{Status: StatusDisabled}))
	require.Equal(t, error(ErrUserMigrated), (*AuthService)(nil).InactiveUserError(&User{Status: StatusMigrated}))
}
