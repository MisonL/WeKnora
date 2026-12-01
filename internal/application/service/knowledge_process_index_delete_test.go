package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type recordingChunkIDDeleter struct {
	batches [][]string
}

func (d *recordingChunkIDDeleter) DeleteByChunkIDList(
	_ context.Context, ids []string, _ int, _ string,
) error {
	d.batches = append(d.batches, append([]string(nil), ids...))
	return nil
}

// OpenSearch rejects a synchronous delete of more than 1000 ids, so a large
// document's failure cleanup must split the run's chunks instead of sending
// them all at once and leaving the vectors behind.
func TestDeleteIndexedChunksBatchesByEngineLimit(t *testing.T) {
	ids := make([]string, indexDeleteBatchSize*2+1)
	for i := range ids {
		ids[i] = "c"
	}
	engine := &recordingChunkIDDeleter{}

	require.NoError(t, deleteIndexedChunks(context.Background(), engine, ids, 8, "document"))
	require.Len(t, engine.batches, 3)
	require.Len(t, engine.batches[0], indexDeleteBatchSize)
	require.Len(t, engine.batches[1], indexDeleteBatchSize)
	require.Len(t, engine.batches[2], 1)
}
