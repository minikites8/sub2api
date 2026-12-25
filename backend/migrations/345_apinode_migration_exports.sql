-- 自助迁移到 CoveOne 的导出记录。两个用户 ID 均唯一，保证双向 1:1。
CREATE TABLE IF NOT EXISTS apinode_migration_exports (
    export_id        TEXT PRIMARY KEY CHECK (export_id ~ '^mig_[0-9a-f]{32}$'),
    apinode_user_id  BIGINT NOT NULL UNIQUE REFERENCES users(id) ON DELETE RESTRICT,
    coveone_user_id  BIGINT NOT NULL UNIQUE,
    coveone_email    TEXT NOT NULL,
    nonce            CHAR(32) NOT NULL UNIQUE,
    status           TEXT NOT NULL DEFAULT 'frozen'
                     CHECK (status IN ('frozen','claimed','completed')),
    estimate         JSONB NOT NULL,
    keys             JSONB NOT NULL,      -- 只存 ID 与元数据，绝不存明文 Key
    options          JSONB NOT NULL,
    balance_before   NUMERIC(20,8),
    paid_usd         NUMERIC(20,8) CHECK (paid_usd >= 0),
    gift_usd         NUMERIC(20,8) CHECK (gift_usd >= 0),
    affiliate_usd    NUMERIC(20,8) CHECK (affiliate_usd >= 0),
    result           JSONB,
    frozen_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    claimed_at       TIMESTAMPTZ,
    completed_at     TIMESTAMPTZ,
    CHECK (status = 'frozen' OR (paid_usd IS NOT NULL AND gift_usd IS NOT NULL
                                 AND claimed_at IS NOT NULL))
);

-- 余额写入口有二十多处，冻结统一由触发器兜底：已迁移用户不可恢复状态、不可入账，
-- 但允许扣减，使迟到的用量仍能结算。人工回滚须在事务内设置 apinode.migration_admin='on'。
CREATE OR REPLACE FUNCTION guard_migrated_user() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.status = 'migrated'
       AND COALESCE(current_setting('apinode.migration_admin', true), '') <> 'on' THEN
        IF NEW.status IS DISTINCT FROM 'migrated' THEN
            RAISE EXCEPTION 'migrated user status is final' USING ERRCODE = '23514';
        END IF;
        IF NEW.balance > OLD.balance THEN
            RAISE EXCEPTION 'migrated user cannot be credited' USING ERRCODE = '23514';
        END IF;
    END IF;
    RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS users_guard_migrated ON users;
CREATE TRIGGER users_guard_migrated BEFORE UPDATE OF status, balance ON users
FOR EACH ROW EXECUTE FUNCTION guard_migrated_user();
