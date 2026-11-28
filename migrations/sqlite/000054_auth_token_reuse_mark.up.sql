-- Reuse detection tears down every session, but the revoke can race the token
-- mint that won the rotation (parity with versioned migration 000138).
ALTER TABLE auth_tokens ADD COLUMN reuse_marked BOOLEAN NOT NULL DEFAULT 0;
