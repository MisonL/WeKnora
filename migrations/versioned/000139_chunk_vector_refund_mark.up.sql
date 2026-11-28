-- Migration: 000139_chunk_vector_refund_mark
-- A deleted FAQ chunk's vector bytes must return to the storage ledgers exactly
-- once, even though the synchronous vector delete, the durable
-- faq_index:delete_if_deleted cleanup task, and retries of either can all
-- report the same removal. Whoever flips this marker from NULL owns that row's
-- refund: the claim, the tenants.storage_used subtraction and the
-- knowledges.storage_size subtraction commit in one transaction, so a refund
-- cannot be recorded without being paid, or paid twice.
--
-- A path that refunds a whole document's bytes in bulk (deleting a knowledge, a
-- knowledge list, or a knowledge base) stamps the marker and moves the meter in
-- the same transaction, so the per-chunk settlement cannot pay those bytes a
-- second time later.
--
-- The claim is taken only on rows that are already soft-deleted, so the marker
-- can never stall the billing of a live chunk, and it is written only by the
-- claim and stamp statements: full-row chunk saves omit the column.
ALTER TABLE chunks ADD COLUMN IF NOT EXISTS vector_refunded_at TIMESTAMPTZ;

COMMENT ON COLUMN chunks.vector_refunded_at IS
  'Set when the vector-store bytes of this soft-deleted chunk were returned to the storage ledgers; claimed by exactly one refund path';
