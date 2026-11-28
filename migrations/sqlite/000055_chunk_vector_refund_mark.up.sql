-- A deleted FAQ chunk's vector bytes must return to the storage ledgers exactly
-- once; whoever flips this marker from NULL owns that row's refund, and the
-- claim commits together with both ledger subtractions (parity with versioned
-- migration 000139). Bulk document deletes stamp it and move the meter in one
-- transaction, so the per-chunk settlement cannot pay the same bytes again.
ALTER TABLE chunks ADD COLUMN vector_refunded_at DATETIME;
