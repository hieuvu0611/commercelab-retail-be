-- +goose Up
CREATE TEMPORARY TABLE removable_demo_users ON COMMIT DROP AS
    SELECT u.id FROM iam.users u
    WHERE u.id IN ('user-lan', 'staff-wh-hcm', 'staff-wh-hn', 'staff-cskh', 'staff-finance', 'mgr-ops', 'staff-admin',
                   'staff-product', 'staff-marketing', 'staff-whm-hcm', 'staff-whm-all', 'staff-delivery-coord')
      AND NOT u.is_active
      AND u.password_hash IN ('8d969eef6ecad3c29a3a629280e686cf0c3f5d5a86aff3ca12020c923adc6c92',
                              '$argon2id$v=19$m=19456,t=2,p=1$Y29tbWVyY2VsYWItZGV2IQ$T0z8uA0OLoGs98KpaLlVwoIuImdW9D73LWf17+VAaKk')
      AND NOT EXISTS (SELECT 1 FROM iam.role_grant_requests r WHERE r.target_user_id = u.id);
DELETE FROM iam.user_roles WHERE user_id IN (SELECT id FROM removable_demo_users);
DELETE FROM iam.users WHERE id IN (SELECT id FROM removable_demo_users);

-- +goose Down
SELECT 1;
