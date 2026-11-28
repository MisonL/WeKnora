package service

import (
	"context"
	"errors"
	"testing"

	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// retryingEnqueuerStub fails a configurable number of enqueues before accepting.
type retryingEnqueuerStub struct {
	interfaces.TaskEnqueuer
	failures int
	tasks    []*asynq.Task
}

func (e *retryingEnqueuerStub) Enqueue(task *asynq.Task, _ ...asynq.Option) (*asynq.TaskInfo, error) {
	if e.failures > 0 {
		e.failures--
		return nil, errors.New("queue store unavailable")
	}
	e.tasks = append(e.tasks, task)
	return &asynq.TaskInfo{ID: "t"}, nil
}

func fallbackTestContext(canceled bool) context.Context {
	ctx := context.WithValue(context.Background(), types.TenantInfoContextKey, &types.Tenant{ID: 1})
	if canceled {
		c, cancel := context.WithCancel(ctx)
		cancel()
		return c
	}
	return ctx
}

func fallbackTestKB() *types.KnowledgeBase {
	return &types.KnowledgeBase{ID: "kb-1", EmbeddingModelID: "emb-1"}
}

// The hand-over is the only record of vectors whose rows are already
// soft-deleted; a transient queue failure must be retried instead of leaving
// them to a log line.
func TestFAQIndexDeleteFallbackRetriesTransientEnqueueFailure(t *testing.T) {
	enqueuer := &retryingEnqueuerStub{failures: 2}
	svc := &knowledgeService{task: enqueuer}

	svc.enqueueOneFAQIndexDeleteFallback(fallbackTestContext(false), 1, fallbackTestKB(),
		[]string{"c-1", "c-2"}, true, 0)

	require.Len(t, enqueuer.tasks, 1, "the third attempt must be enqueued")
	assert.Equal(t, types.TypeIndexDeleteIfDeleted, enqueuer.tasks[0].Type())
}

// A caller that went away must not take the hand-over with it: the rows are
// already unreachable and only this task can clean their vectors.
func TestFAQIndexDeleteFallbackEnqueuesDespiteCanceledCaller(t *testing.T) {
	enqueuer := &retryingEnqueuerStub{}
	svc := &knowledgeService{task: enqueuer}

	svc.enqueueOneFAQIndexDeleteFallback(fallbackTestContext(true), 1, fallbackTestKB(),
		[]string{"c-1"}, true, 0)

	require.Len(t, enqueuer.tasks, 1, "a canceled caller must not skip the hand-over")
}

// After the retry budget is spent the failure is terminal, and the call must
// not panic or block.
func TestFAQIndexDeleteFallbackGivesUpAfterRetries(t *testing.T) {
	enqueuer := &retryingEnqueuerStub{failures: 100}
	svc := &knowledgeService{task: enqueuer}

	svc.enqueueOneFAQIndexDeleteFallback(fallbackTestContext(false), 1, fallbackTestKB(),
		[]string{"c-1"}, true, 0)

	assert.Empty(t, enqueuer.tasks)
	assert.Equal(t, 97, enqueuer.failures, "exactly three attempts are made")
}
