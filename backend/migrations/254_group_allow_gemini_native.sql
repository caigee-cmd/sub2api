ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS allow_gemini_native BOOLEAN NOT NULL DEFAULT FALSE;

COMMENT ON COLUMN groups.allow_gemini_native IS
    'Whether this OpenAI group accepts the Gemini native API (/v1beta). Only accounts with the Gemini upstream protocol can serve these requests';
