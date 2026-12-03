-- Migration: 000142_embed_visitor_binding_secret (down)
ALTER TABLE embed_channels DROP COLUMN IF EXISTS visitor_binding_secret;
