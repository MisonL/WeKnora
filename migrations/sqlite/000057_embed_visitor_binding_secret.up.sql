-- Server-side secret for host-bound embed visitor ids (parity with versioned
-- migration 000142). Existing rows keep the empty default and reject
-- visitor-bound exchange until an admin rotates a secret in.
ALTER TABLE embed_channels ADD COLUMN visitor_binding_secret VARCHAR(128) NOT NULL DEFAULT '';
