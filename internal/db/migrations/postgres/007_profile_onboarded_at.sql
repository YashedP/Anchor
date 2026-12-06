-- +goose Up
-- Onboarding is product state, so it moves from users to profiles. users now
-- holds identity columns only, and completing onboarding no longer has to
-- write identity storage.
ALTER TABLE profiles ADD COLUMN onboarded_at TIMESTAMPTZ(0) NULL;

UPDATE profiles
SET onboarded_at = (SELECT users.onboarded_at FROM users WHERE users.id = profiles.user_id);

ALTER TABLE users DROP COLUMN onboarded_at;

-- +goose Down
ALTER TABLE users ADD COLUMN onboarded_at TIMESTAMPTZ(0) NULL;

UPDATE users
SET onboarded_at = (SELECT profiles.onboarded_at FROM profiles WHERE profiles.user_id = users.id);

ALTER TABLE profiles DROP COLUMN onboarded_at;
