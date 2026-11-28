-- Migration: 000139_chunk_vector_refund_mark (down)
ALTER TABLE chunks DROP COLUMN IF EXISTS vector_refunded_at;
