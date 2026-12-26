package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/migrationproto"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// migrationPendingOrderStatuses 是仍可能影响余额的订单状态。
var migrationPendingOrderStatuses = []string{
	service.OrderStatusPending,
	service.OrderStatusPaid,
	service.OrderStatusRecharging,
	service.OrderStatusRefundRequested,
	service.OrderStatusRefunding,
	service.OrderStatusRefundPending,
}

// migrationPaidOrderStatuses 是认定为付费用户的已成交支付订单状态（不含全额退款）。
var migrationPaidOrderStatuses = []string{
	service.OrderStatusCompleted,
	service.OrderStatusPartiallyRefunded,
}

// 等待迟到用量入账时建议的轮询间隔（秒）。
const migrationPendingUsageRetrySeconds = 5

type apinodeMigrationRepository struct {
	db *sql.DB
}

func NewApinodeMigrationRepository(db *sql.DB) service.ApinodeMigrationRepository {
	return &apinodeMigrationRepository{db: db}
}

const selectMigrationExportSQL = `
SELECT e.export_id, e.apinode_user_id, u.email, e.coveone_user_id, e.coveone_email, e.nonce, e.status,
       e.estimate, e.keys, e.options,
       COALESCE(e.paid_usd::text, ''), COALESCE(e.gift_usd::text, ''), e.is_paid_user, e.claimed_at
FROM apinode_migration_exports e
JOIN users u ON u.id = e.apinode_user_id
WHERE e.nonce = $1 AND e.coveone_user_id = $2`

func (r *apinodeMigrationRepository) FindByIntent(ctx context.Context, nonce string, coveoneUserID int64) (*service.ApinodeMigrationExport, error) {
	return scanMigrationExport(r.db.QueryRowContext(ctx, selectMigrationExportSQL, nonce, coveoneUserID))
}

func (r *apinodeMigrationRepository) Preview(ctx context.Context, userID int64) (*service.ApinodeMigrationSnapshot, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	snapshot, err := loadMigrationSnapshot(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	return snapshot, tx.Commit()
}

func (r *apinodeMigrationRepository) Freeze(ctx context.Context, userID int64, build func(*service.ApinodeMigrationSnapshot) (*service.ApinodeMigrationExport, error)) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	snapshot, err := loadMigrationSnapshot(ctx, tx, userID)
	if err != nil {
		return err
	}
	export, err := build(snapshot)
	if err != nil {
		return err
	}
	estimate, err := json.Marshal(export.Estimate)
	if err != nil {
		return err
	}
	keys, err := json.Marshal(export.Keys)
	if err != nil {
		return err
	}
	options, err := json.Marshal(export.Options)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `
INSERT INTO apinode_migration_exports
    (export_id, apinode_user_id, coveone_user_id, coveone_email, nonce, estimate, keys, options)
VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7::jsonb, $8::jsonb)`,
		export.ExportID, userID, export.CoveOneUserID, export.CoveOneEmail, export.Nonce,
		string(estimate), string(keys), string(options)); err != nil {
		return translatePersistenceError(err, nil, service.ErrMigrationTargetTaken)
	}
	if _, err = tx.ExecContext(ctx, `UPDATE users SET status = $2, updated_at = NOW() WHERE id = $1`, userID, service.StatusMigrated); err != nil {
		return fmt.Errorf("freeze migrated user: %w", err)
	}
	return tx.Commit()
}

func (r *apinodeMigrationRepository) Claim(ctx context.Context, nonce string, coveoneUserID int64, settle time.Duration) (*service.ApinodeMigrationExport, map[int64]service.ApinodeMigrationLiveKey, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var exportID, status string
	var userID int64
	var settleRemaining int
	err = tx.QueryRowContext(ctx, `
SELECT export_id, apinode_user_id, status,
       CEIL(EXTRACT(EPOCH FROM frozen_at + make_interval(secs => $3) - NOW()))::int
FROM apinode_migration_exports
WHERE nonce = $1 AND coveone_user_id = $2
FOR UPDATE`, nonce, coveoneUserID, settle.Seconds()).Scan(&exportID, &userID, &status, &settleRemaining)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, service.ErrMigrationExportNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	switch status {
	case service.MigrationExportCompleted:
		return nil, nil, service.ErrMigrationAlreadyCompleted
	case service.MigrationExportFrozen:
		if settleRemaining > 0 {
			return nil, nil, service.NewMigrationSettlingError(settleRemaining)
		}
		if err = finalizeMigrationAmounts(ctx, tx, exportID, userID); err != nil {
			return nil, nil, err
		}
	}

	export, err := scanMigrationExport(tx.QueryRowContext(ctx, selectMigrationExportSQL, nonce, coveoneUserID))
	if err != nil {
		return nil, nil, err
	}
	live, err := loadMigrationLiveKeys(ctx, tx, export)
	if err != nil {
		return nil, nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, nil, err
	}
	return export, live, nil
}

func (r *apinodeMigrationRepository) Complete(ctx context.Context, ack migrationproto.AckRequest) error {
	result, err := json.Marshal(ack)
	if err != nil {
		return err
	}
	res, err := r.db.ExecContext(ctx, `
UPDATE apinode_migration_exports
SET status = 'completed', completed_at = NOW(), result = $3::jsonb
WHERE export_id = $1 AND coveone_user_id = $2 AND status = 'claimed'`, ack.ExportID, ack.CoveOneUserID, string(result))
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil || affected > 0 {
		return err
	}
	var status string
	err = r.db.QueryRowContext(ctx, `
SELECT status FROM apinode_migration_exports WHERE export_id = $1 AND coveone_user_id = $2`,
		ack.ExportID, ack.CoveOneUserID).Scan(&status)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return service.ErrMigrationExportNotFound
	case err != nil:
		return err
	case status != service.MigrationExportCompleted:
		return service.ErrMigrationNotClaimed
	}
	return nil
}

// loadMigrationSnapshot 锁定用户行、清理过期签到奖励后读取资产。
// 到期返利只计算不落库，真正的解冻在定稿时进行。
func loadMigrationSnapshot(ctx context.Context, tx *sql.Tx, userID int64) (*service.ApinodeMigrationSnapshot, error) {
	if err := lockMigrationUser(ctx, tx, userID); err != nil {
		return nil, err
	}
	if err := expireDailyCheckinRewards(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("expire daily check-in rewards: %w", err)
	}
	s := &service.ApinodeMigrationSnapshot{}
	err := tx.QueryRowContext(ctx, `
SELECT u.email, u.role, u.status,
       GREATEST(u.balance - u.gift_balance, 0)::numeric(20,8)::text,
       LEAST(u.gift_balance, GREATEST(u.balance, 0))::numeric(20,8)::text,
       GREATEST(-u.balance, 0)::numeric(20,8)::text,
       GREATEST(COALESCE(ua.aff_quota, 0) + matured.amount, 0)::numeric(20,8)::text,
       GREATEST(COALESCE(ua.aff_frozen_quota, 0) - matured.amount, 0)::numeric(20,8)::text,
       (
           GREATEST(u.balance - u.gift_balance, 0) > 0
           OR EXISTS (SELECT 1 FROM payment_orders p WHERE p.user_id = u.id AND p.status = ANY($3))
       ),
       u.frozen_balance > 0 OR u.frozen_gift_balance > 0,
       EXISTS (SELECT 1 FROM payment_orders p WHERE p.user_id = u.id AND p.status = ANY($2)),
       EXISTS (SELECT 1 FROM auto_credit_ledger l WHERE l.user_id = u.id AND l.status = 'pending')
FROM users u
LEFT JOIN user_affiliates ua ON ua.user_id = u.id
CROSS JOIN LATERAL (
    SELECT COALESCE(SUM(l.amount), 0) AS amount
    FROM user_affiliate_ledger l
    WHERE l.user_id = u.id AND l.frozen_until IS NOT NULL AND l.frozen_until <= NOW()
) matured
WHERE u.id = $1`, userID, pq.Array(migrationPendingOrderStatuses), pq.Array(migrationPaidOrderStatuses)).Scan(
		&s.Email, &s.Role, &s.Status, &s.PaidUSD, &s.GiftUSD, &s.DebtUSD, &s.AffiliateUSD, &s.FrozenAffiliateUSD,
		&s.IsPaidUser, &s.HasFrozenBalance, &s.HasPendingPayment, &s.HasOutstandingAutoCredit)
	if err != nil {
		return nil, fmt.Errorf("load migration balances: %w", err)
	}
	if s.Subscriptions, err = loadMigrationSubscriptions(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("load migration subscriptions: %w", err)
	}
	if s.Keys, err = loadMigrationSourceKeys(ctx, tx, userID); err != nil {
		return nil, fmt.Errorf("load migration api keys: %w", err)
	}
	return s, nil
}

func lockMigrationUser(ctx context.Context, tx *sql.Tx, userID int64) error {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, userID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrUserNotFound
	}
	return err
}

func loadMigrationSubscriptions(ctx context.Context, tx *sql.Tx, userID int64) ([]service.ApinodeMigrationSubscription, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT COALESCE(g.name, ''), us.expires_at
FROM user_subscriptions us
LEFT JOIN groups g ON g.id = us.group_id
WHERE us.user_id = $1 AND us.deleted_at IS NULL AND us.status = $2 AND us.expires_at > NOW()
ORDER BY us.id`, userID, service.SubscriptionStatusActive)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var subscriptions []service.ApinodeMigrationSubscription
	for rows.Next() {
		var sub service.ApinodeMigrationSubscription
		if err := rows.Scan(&sub.GroupName, &sub.ExpiresAt); err != nil {
			return nil, err
		}
		sub.ExpiresAt = sub.ExpiresAt.UTC()
		subscriptions = append(subscriptions, sub)
	}
	return subscriptions, rows.Err()
}

func loadMigrationSourceKeys(ctx context.Context, tx *sql.Tx, userID int64) ([]service.ApinodeMigrationSourceKey, error) {
	rows, err := tx.QueryContext(ctx, `
SELECT k.id, k.key, k.name, k.status, k.expires_at,
       COALESCE(k.group_id, 0), COALESCE(g.name, ''), COALESCE(g.platform, ''),
       k.quota > 0 OR k.rate_limit_5h > 0 OR k.rate_limit_1d > 0 OR k.rate_limit_7d > 0,
       trim_scale(k.quota)::text, trim_scale(k.rate_limit_5h)::text,
       trim_scale(k.rate_limit_1d)::text, trim_scale(k.rate_limit_7d)::text,
       array_remove(ARRAY[
           CASE WHEN k.concurrency_limit > 0 THEN 'concurrency_limit' END,
           CASE WHEN jsonb_typeof(k.group_ids) = 'array' AND jsonb_array_length(k.group_ids) > 1 THEN 'extra_groups' END,
           CASE WHEN k.model_mapping <> '{}'::jsonb THEN 'model_mapping' END,
           CASE WHEN k.reasoning_effort <> '' THEN 'reasoning_effort' END,
           CASE WHEN NOT k.allow_long_context THEN 'long_context_disabled' END,
           CASE WHEN k.context_token_limit > 0 THEN 'context_token_limit' END
       ], NULL)
FROM api_keys k
LEFT JOIN groups g ON g.id = k.group_id
WHERE k.user_id = $1 AND k.deleted_at IS NULL
ORDER BY k.id`, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var keys []service.ApinodeMigrationSourceKey
	for rows.Next() {
		var key service.ApinodeMigrationSourceKey
		if err := rows.Scan(&key.ID, &key.Key, &key.Name, &key.Status, &key.ExpiresAt,
			&key.GroupID, &key.GroupName, &key.Platform, &key.HasLimits,
			&key.Limits.Quota, &key.Limits.RateLimit5h, &key.Limits.RateLimit1d, &key.Limits.RateLimit7d,
			pq.Array(&key.DroppedSettings)); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// finalizeMigrationAmounts 在迟到用量全部入账后定稿金额并清空源资产，只执行一次。
// 金额全程在 SQL NUMERIC 中计算；透支留在本站，不向 CoveOne 传递。
func finalizeMigrationAmounts(ctx context.Context, tx *sql.Tx, exportID string, userID int64) error {
	if err := lockMigrationUser(ctx, tx, userID); err != nil {
		return err
	}
	var pending bool
	if err := tx.QueryRowContext(ctx, `
SELECT EXISTS (
    SELECT 1 FROM usage_billing_events e
    JOIN api_keys k ON k.id = e.api_key_id
    WHERE e.state = 'pending' AND k.user_id = $1
)`, userID).Scan(&pending); err != nil {
		return fmt.Errorf("check pending usage: %w", err)
	}
	if pending {
		return service.NewMigrationSettlingError(migrationPendingUsageRetrySeconds)
	}

	for _, step := range []struct {
		name  string
		query string
		args  []any
	}{
		{"thaw affiliate quota", `
WITH matured AS (
    UPDATE user_affiliate_ledger
    SET frozen_until = NULL, updated_at = NOW()
    WHERE user_id = $1 AND frozen_until IS NOT NULL AND frozen_until <= NOW()
    RETURNING amount
), total AS (
    SELECT COALESCE(SUM(amount), 0) AS amount FROM matured
)
UPDATE user_affiliates ua
SET aff_quota = ua.aff_quota + total.amount,
    aff_frozen_quota = GREATEST(ua.aff_frozen_quota - total.amount, 0),
    updated_at = NOW()
FROM total
WHERE ua.user_id = $1 AND total.amount > 0`, []any{userID}},
		// 锁住返利行，避免读取与清零之间有新返利入账。
		{"lock affiliate quota", `SELECT 1 FROM user_affiliates WHERE user_id = $1 FOR UPDATE`, []any{userID}},
		{"finalize amounts", `
WITH amounts AS (
    SELECT u.balance,
           GREATEST(u.balance - u.gift_balance, 0) AS paid,
           LEAST(u.gift_balance, GREATEST(u.balance, 0)) AS gift,
           GREATEST(COALESCE(ua.aff_quota, 0), 0) AS affiliate,
           (
               GREATEST(u.balance - u.gift_balance, 0) > 0
               OR EXISTS (SELECT 1 FROM payment_orders p WHERE p.user_id = u.id AND p.status = ANY($3))
           ) AS is_paid_user
    FROM users u
    LEFT JOIN user_affiliates ua ON ua.user_id = u.id
    WHERE u.id = $2
)
UPDATE apinode_migration_exports e
SET status = 'claimed',
    balance_before = a.balance,
    paid_usd = a.paid,
    gift_usd = a.gift + a.affiliate,
    affiliate_usd = a.affiliate,
    is_paid_user = a.is_paid_user,
    claimed_at = NOW()
FROM amounts a
WHERE e.export_id = $1`, []any{exportID, userID, pq.Array(migrationPaidOrderStatuses)}},
		{"clear affiliate quota", `UPDATE user_affiliates SET aff_quota = 0, updated_at = NOW() WHERE user_id = $1 AND aff_quota > 0`, []any{userID}},
		{"clear daily check-in rewards", `UPDATE daily_checkin_rewards SET remaining_amount = 0, updated_at = NOW() WHERE user_id = $1 AND remaining_amount > 0`, []any{userID}},
		{"clear balance", `
UPDATE users
SET balance = LEAST(balance, 0), gift_balance = 0, gift_balance_expires_at = NULL, updated_at = NOW()
WHERE id = $1`, []any{userID}},
	} {
		if _, err := tx.ExecContext(ctx, step.query, step.args...); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
	}
	return nil
}

func loadMigrationLiveKeys(ctx context.Context, tx *sql.Tx, export *service.ApinodeMigrationExport) (map[int64]service.ApinodeMigrationLiveKey, error) {
	ids := make([]int64, 0, len(export.Keys))
	for _, key := range export.Keys {
		if key.SkipReason == "" {
			ids = append(ids, key.SourceKeyID)
		}
	}
	rows, err := tx.QueryContext(ctx, `
SELECT id, key, name, status, expires_at,
       COALESCE(ip_whitelist, '[]'::jsonb), COALESCE(ip_blacklist, '[]'::jsonb)
FROM api_keys
WHERE id = ANY($1) AND user_id = $2 AND deleted_at IS NULL`, pq.Array(ids), export.ApinodeUserID)
	if err != nil {
		return nil, fmt.Errorf("load migration live keys: %w", err)
	}
	defer func() { _ = rows.Close() }()
	live := make(map[int64]service.ApinodeMigrationLiveKey, len(ids))
	for rows.Next() {
		var id int64
		var key service.ApinodeMigrationLiveKey
		var whitelist, blacklist []byte
		if err := rows.Scan(&id, &key.Key, &key.Name, &key.Status, &key.ExpiresAt, &whitelist, &blacklist); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(whitelist, &key.IPWhitelist); err != nil {
			return nil, fmt.Errorf("decode api key %d ip whitelist: %w", id, err)
		}
		if err := json.Unmarshal(blacklist, &key.IPBlacklist); err != nil {
			return nil, fmt.Errorf("decode api key %d ip blacklist: %w", id, err)
		}
		live[id] = key
	}
	return live, rows.Err()
}

func scanMigrationExport(row *sql.Row) (*service.ApinodeMigrationExport, error) {
	export := &service.ApinodeMigrationExport{}
	var estimate, keys, options []byte
	var claimedAt sql.NullTime
	err := row.Scan(&export.ExportID, &export.ApinodeUserID, &export.ApinodeEmail, &export.CoveOneUserID,
		&export.CoveOneEmail, &export.Nonce, &export.Status, &estimate, &keys, &options,
		&export.PaidUSD, &export.GiftUSD, &export.IsPaidUser, &claimedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrMigrationExportNotFound
	}
	if err != nil {
		return nil, err
	}
	export.ClaimedAt = claimedAt.Time
	if err := json.Unmarshal(estimate, &export.Estimate); err != nil {
		return nil, fmt.Errorf("decode migration estimate: %w", err)
	}
	if err := json.Unmarshal(keys, &export.Keys); err != nil {
		return nil, fmt.Errorf("decode migration keys: %w", err)
	}
	if err := json.Unmarshal(options, &export.Options); err != nil {
		return nil, fmt.Errorf("decode migration options: %w", err)
	}
	return export, nil
}
