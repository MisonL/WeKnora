-- Migration: 000057_embed_visitor_binding_secret (down)
ALTER TABLE embed_channels DROP COLUMN visitor_binding_secret;
