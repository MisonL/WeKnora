-- Migration: 000138_auth_token_reuse_mark
-- Reuse detection tears down every session, but the revoke can race the token
-- mint that won the rotation: if the bulk revoke commits before the winner's
-- new token rows are inserted, those rows survive it. The loser therefore
-- marks the replayed refresh row before revoking; the winner re-reads that
-- mark after inserting its pair and tears its own session down when set.
ALTER TABLE auth_tokens ADD COLUMN IF NOT EXISTS reuse_marked BOOLEAN NOT NULL DEFAULT false;

COMMENT ON COLUMN auth_tokens.reuse_marked IS
  'Set when this refresh token was presented again after rotation; the rotation that consumed it re-checks this flag after minting';
