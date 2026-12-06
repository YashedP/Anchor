-- +goose Up
-- A lost-response recovery now consumes the previous refresh token: the session
-- is left without one, so that token can never recover again. Before this
-- migration a recovery kept the token as previous and restarted its grace
-- clock, which let anyone still holding it recover again later. A row cannot
-- show whether its previous token was already used that way, so every
-- session's previous token is cleared. All superseded tokens stay recorded,
-- so presenting one after its grace window is still detected as reuse; the
-- only cost is that a rotating response lost just before the deploy cannot be
-- recovered and that browser signs in again. No other data changes.
UPDATE sessions SET previous_token_hash = NULL WHERE previous_token_hash IS NOT NULL;

-- +goose Down
-- Cleared previous tokens cannot be restored; the schema is unchanged.
SELECT 1;
