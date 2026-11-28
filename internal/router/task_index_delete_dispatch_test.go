package router

import (
	"context"
	"testing"

	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/assert"

	"github.com/Tencent/WeKnora/internal/types"
)

// asynq's ServeMux matches an exact task type first and only then the longest
// registered prefix (servemux.go match()). Keeping the pre-r26 cleanup name
// registered is what lets an upgrade drain tasks an older release queued under
// it; without the exact entry they fall to the "index:delete" prefix, whose
// handler belongs to the same function but was written for the plain task.
func TestIndexDeleteCleanupTypesDispatchExactly(t *testing.T) {
	mux := asynq.NewServeMux()
	noop := func(context.Context, *asynq.Task) error { return nil }
	registerIndexDeleteHandlers(mux, noop)

	for _, want := range []string{
		types.TypeIndexDelete,
		types.TypeIndexDeleteIfDeleted,
		types.TypeIndexDeleteIfDeletedLegacy,
	} {
		_, pattern := mux.Handler(asynq.NewTask(want, nil))
		assert.Equal(t, want, pattern, "task type %q must resolve to its exact handler", want)
	}
	assert.Equal(t, "faq_index:delete_if_deleted", types.TypeIndexDeleteIfDeleted)
	assert.Equal(t, "index:delete_if_deleted", types.TypeIndexDeleteIfDeletedLegacy)
}
