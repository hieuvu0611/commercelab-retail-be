-- +goose Up
WITH published AS (
    UPDATE iam.users
    SET is_active = FALSE
    WHERE password_hash IN (
        '8d969eef6ecad3c29a3a629280e686cf0c3f5d5a86aff3ca12020c923adc6c92',
        '$argon2id$v=19$m=19456,t=2,p=1$Y29tbWVyY2VsYWItZGV2IQ$T0z8uA0OLoGs98KpaLlVwoIuImdW9D73LWf17+VAaKk'
    )
    RETURNING id
)
UPDATE iam.refresh_tokens t
SET revoked_at = NOW()
FROM published p
WHERE t.user_id = p.id AND t.revoked_at IS NULL;

-- +goose Down
UPDATE iam.users
SET is_active = TRUE
WHERE deleted_at IS NULL
  AND password_hash = '$argon2id$v=19$m=19456,t=2,p=1$Y29tbWVyY2VsYWItZGV2IQ$T0z8uA0OLoGs98KpaLlVwoIuImdW9D73LWf17+VAaKk';
