//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/migrationproto"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func migrationTestExport(t *testing.T, userID, coveoneUserID int64, keys ...service.ApinodeMigrationExportKey) *service.ApinodeMigrationExport {
	t.Helper()
	exportID, err := migrationproto.GenerateExportID()
	require.NoError(t, err)
	nonce, err := migrationproto.GenerateNonce()
	require.NoError(t, err)
	return &service.ApinodeMigrationExport{
		ExportID: exportID, ApinodeUserID: userID, CoveOneUserID: coveoneUserID,
		CoveOneEmail: "u@example.com", Nonce: nonce, Keys: keys,
	}
}

func freezeMigrationTestUser(ctx context.Context, repo service.ApinodeMigrationRepository, export *service.ApinodeMigrationExport) error {
	return repo.Freeze(ctx, export.ApinodeUserID, func(s *service.ApinodeMigrationSnapshot) (*service.ApinodeMigrationExport, error) {
		if s.Status == service.StatusMigrated {
			return nil, service.ErrUserMigrated
		}
		return export, nil
	})
}

func TestApinodeMigrationRepositoryLifecycle(t *testing.T) {
	ctx := context.Background()
	repo := NewApinodeMigrationRepository(integrationDB)
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := integrationDB.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	group := mustCreateGroup(t, integrationEntClient, &service.Group{Name: "migration-" + uuid.NewString(), Platform: service.PlatformOpenAI})
	user := mustCreateUser(t, integrationEntClient, &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash"})
	key := mustCreateApiKey(t, integrationEntClient, &service.APIKey{UserID: user.ID, Key: "sk-" + uuid.NewString(), GroupID: &group.ID, Quota: 10})
	exec(`UPDATE users SET balance = 13.34567890, gift_balance = 1 WHERE id = $1`, user.ID)
	exec(`INSERT INTO user_affiliates (user_id, aff_code, aff_quota, aff_frozen_quota) VALUES ($1, $2, 0.25, 0.75)`, user.ID, uuid.NewString()[:12])
	exec(`INSERT INTO user_affiliate_ledger (user_id, action, amount, frozen_until) VALUES
		($1, 'accrue', 0.25, NOW() - INTERVAL '1 hour'), ($1, 'accrue', 0.5, NOW() + INTERVAL '1 day')`, user.ID)

	snapshot, err := repo.Preview(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, "12.34567890", snapshot.PaidUSD)
	require.Equal(t, "1.00000000", snapshot.GiftUSD)
	require.Equal(t, "0.00000000", snapshot.DebtUSD)
	require.Equal(t, "0.50000000", snapshot.AffiliateUSD)
	require.Equal(t, "0.50000000", snapshot.FrozenAffiliateUSD)
	require.True(t, snapshot.IsPaidUser)
	require.False(t, snapshot.HasFrozenBalance || snapshot.HasPendingPayment || snapshot.HasOutstandingAutoCredit)
	require.Len(t, snapshot.Keys, 1)
	require.True(t, snapshot.Keys[0].HasLimits)
	require.Equal(t, "10", snapshot.Keys[0].Limits.Quota)
	require.Equal(t, group.ID, snapshot.Keys[0].GroupID)
	require.Empty(t, snapshot.Keys[0].DroppedSettings)

	export := migrationTestExport(t, user.ID, user.ID, service.ApinodeMigrationExportKey{SourceKeyID: key.ID, LimitsCleared: true})
	require.NoError(t, freezeMigrationTestUser(ctx, repo, export))
	require.ErrorIs(t, freezeMigrationTestUser(ctx, repo, export), service.ErrUserMigrated)

	// 冻结后不可恢复状态、不可入账，但迟到用量仍可扣减。
	_, err = integrationDB.ExecContext(ctx, `UPDATE users SET status = 'active' WHERE id = $1`, user.ID)
	require.ErrorContains(t, err, "migrated user status is final")
	_, err = integrationDB.ExecContext(ctx, `UPDATE users SET balance = balance + 1 WHERE id = $1`, user.ID)
	require.ErrorContains(t, err, "migrated user cannot be credited")
	exec(`UPDATE users SET balance = balance - 0.00000001, gift_balance = gift_balance - 0.00000001 WHERE id = $1`, user.ID)

	_, _, err = repo.Claim(ctx, export.Nonce, export.CoveOneUserID, time.Hour)
	require.ErrorIs(t, err, service.ErrMigrationSettling)
	requestID := uuid.NewString()
	exec(`INSERT INTO usage_billing_events (request_id, api_key_id, request_fingerprint, schema_version, payload, observed_at)
		VALUES ($1, $2, 'fp', 1, '{}'::jsonb, NOW())`, requestID, key.ID)
	_, _, err = repo.Claim(ctx, export.Nonce, export.CoveOneUserID, 0)
	require.ErrorIs(t, err, service.ErrMigrationSettling)
	exec(`UPDATE usage_billing_events SET state = 'complete' WHERE request_id = $1`, requestID)
	require.ErrorIs(t, repo.Complete(ctx, migrationproto.AckRequest{ExportID: export.ExportID, CoveOneUserID: export.CoveOneUserID}), service.ErrMigrationNotClaimed)

	for range 2 { // 重放返回相同金额
		claimed, live, err := repo.Claim(ctx, export.Nonce, export.CoveOneUserID, 0)
		require.NoError(t, err)
		require.Equal(t, "12.34567890", claimed.PaidUSD)
		require.Equal(t, "1.49999999", claimed.GiftUSD)
		require.True(t, claimed.IsPaidUser)
		require.Equal(t, key.Key, live[key.ID].Key)
	}
	var balance, gift, affiliate string
	require.NoError(t, integrationDB.QueryRowContext(ctx, `
		SELECT u.balance::text, u.gift_balance::text, a.aff_quota::text
		FROM users u JOIN user_affiliates a ON a.user_id = u.id WHERE u.id = $1`, user.ID).Scan(&balance, &gift, &affiliate))
	require.Equal(t, []string{"0.00000000", "0.00000000", "0.00000000"}, []string{balance, gift, affiliate})

	ack := migrationproto.AckRequest{ExportID: export.ExportID, CoveOneUserID: export.CoveOneUserID, Status: "completed", ImportedKeys: 1}
	require.NoError(t, repo.Complete(ctx, ack))
	require.NoError(t, repo.Complete(ctx, ack))
	_, _, err = repo.Claim(ctx, export.Nonce, export.CoveOneUserID, 0)
	require.ErrorIs(t, err, service.ErrMigrationAlreadyCompleted)
	ack.CoveOneUserID++
	require.ErrorIs(t, repo.Complete(ctx, ack), service.ErrMigrationExportNotFound)
}

func TestApinodeMigrationRepositoryDebtAndTargetConflict(t *testing.T) {
	ctx := context.Background()
	repo := NewApinodeMigrationRepository(integrationDB)
	user := mustCreateUser(t, integrationEntClient, &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash"})
	other := mustCreateUser(t, integrationEntClient, &service.User{Email: uuid.NewString() + "@example.com", PasswordHash: "hash"})
	_, err := integrationDB.ExecContext(ctx, `UPDATE users SET balance = -2.5 WHERE id = $1`, user.ID)
	require.NoError(t, err)

	snapshot, err := repo.Preview(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, "2.50000000", snapshot.DebtUSD)

	export := migrationTestExport(t, user.ID, user.ID)
	require.NoError(t, freezeMigrationTestUser(ctx, repo, export))
	require.ErrorIs(t, freezeMigrationTestUser(ctx, repo, migrationTestExport(t, other.ID, export.CoveOneUserID)), service.ErrMigrationTargetTaken)

	claimed, live, err := repo.Claim(ctx, export.Nonce, export.CoveOneUserID, 0)
	require.NoError(t, err)
	require.Empty(t, live)
	require.Equal(t, "0.00000000", claimed.PaidUSD)
	require.Equal(t, "0.00000000", claimed.GiftUSD)
	require.False(t, claimed.IsPaidUser)
	var balance string
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance::text FROM users WHERE id = $1`, user.ID).Scan(&balance))
	require.Equal(t, "-2.50000000", balance)
}
