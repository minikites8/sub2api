-- 记录导出时的付费用户身份，便于 CoveOne 在余额已消耗完的情况下仍准确发放付费用户迁移福利。
ALTER TABLE apinode_migration_exports
    ADD COLUMN IF NOT EXISTS is_paid_user BOOLEAN NOT NULL DEFAULT FALSE;

UPDATE apinode_migration_exports e
SET is_paid_user = TRUE
WHERE COALESCE(e.paid_usd, 0) > 0
   OR EXISTS (
       SELECT 1
       FROM payment_orders p
       WHERE p.user_id = e.apinode_user_id
         AND p.status IN ('COMPLETED', 'PARTIALLY_REFUNDED')
   );
