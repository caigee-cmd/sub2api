ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS model_daily_limits JSONB NOT NULL DEFAULT '[]'::jsonb;

COMMENT ON COLUMN groups.model_daily_limits IS
    'Per-user daily model limits within this group: [{model, requests, tokens, message}]. model is the client-facing model name and may contain *; empty array means no limit';
