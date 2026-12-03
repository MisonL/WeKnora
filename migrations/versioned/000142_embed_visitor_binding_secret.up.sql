-- Migration: 000142_embed_visitor_binding_secret
-- The publish token is public in static embed mode, so it cannot authenticate
-- a visitor_id on /exchange. Channels now carry a server-side secret that the
-- host backend uses to HMAC the visitor id; a channel without one rejects
-- visitor-bound exchange instead of trusting an unsigned id.
ALTER TABLE embed_channels ADD COLUMN IF NOT EXISTS visitor_binding_secret VARCHAR(128) NOT NULL DEFAULT '';
