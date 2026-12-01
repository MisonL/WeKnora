package interfaces

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// TombstoneVectorCleaner retries the vector-delete step for a soft-deleted
// document whose original cleanup did not finish (typically an external
// vector engine refusing the delete). The housekeeping refund retry calls it
// before settling the document's ledger, so bytes whose vectors still exist
// are not refunded and the next sweep tries again.
type TombstoneVectorCleaner interface {
	DeleteTombstoneVectors(ctx context.Context, tenantID uint64, knowledge *types.Knowledge) error
}
