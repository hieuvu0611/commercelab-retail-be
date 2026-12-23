-- +goose Up
DELETE FROM orders.voucher_campaigns v
WHERE v.voucher_code IN ('WELCOME10', 'LASTONE10')
  AND v.version = 1 AND v.reserved_quota = 0 AND v.consumed_quota = 0
  AND NOT EXISTS (SELECT 1 FROM orders.voucher_usages u WHERE u.voucher_code = v.voucher_code);

DELETE FROM orders.promotion_campaigns c
WHERE c.campaign_id IN ('CAMP-TIER1M', 'CAMP-GEAR15')
  AND c.version = 1 AND c.reserved_quota = 0 AND c.consumed_quota = 0
  AND NOT EXISTS (SELECT 1 FROM orders.promotion_usages u WHERE u.campaign_id = c.campaign_id);

-- +goose Down
SELECT 1;
