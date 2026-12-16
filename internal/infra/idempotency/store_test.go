package idempotency

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type sampleResponse struct {
	GroupID string `json:"group_id"`
}

func TestExecuteJSON_MemoryStoreLifecycle(t *testing.T) {
	store := NewMemoryStore()
	ctx := context.Background()

	t.Run("first execution succeeds and completes record", func(t *testing.T) {
		called := 0
		res, isReplay, err := ExecuteJSON(ctx, store, "U1001", "CreateGroup", "key-1", func(execCtx context.Context) (*sampleResponse, error) {
			called++
			return &sampleResponse{GroupID: "G999"}, nil
		})
		require.NoError(t, err)
		assert.False(t, isReplay)
		require.NotNil(t, res)
		assert.Equal(t, "G999", res.GroupID)
		assert.Equal(t, 1, called)

		rec, ok := store.Get("U1001", "CreateGroup", "key-1")
		require.True(t, ok)
		assert.Equal(t, StatusSuccess, rec.Status)
	})

	t.Run("replay execution returns cached response without calling fn", func(t *testing.T) {
		called := 0
		res, isReplay, err := ExecuteJSON(ctx, store, "U1001", "CreateGroup", "key-1", func(execCtx context.Context) (*sampleResponse, error) {
			called++
			return &sampleResponse{GroupID: "G_SHOULD_NOT_EXECUTE"}, nil
		})
		require.NoError(t, err)
		assert.True(t, isReplay)
		require.NotNil(t, res)
		assert.Equal(t, "G999", res.GroupID)
		assert.Equal(t, 0, called)
	})

	t.Run("in progress seeded record returns 429 even with zero UpdatedAt", func(t *testing.T) {
		store.Seed(&Record{
			UserID:         "U1001",
			Operation:      "CreateGroup",
			IdempotencyKey: "key-in-progress",
			Status:         StatusProcessing,
		})
		called := 0
		res, isReplay, err := ExecuteJSON(ctx, store, "U1001", "CreateGroup", "key-in-progress", func(execCtx context.Context) (*sampleResponse, error) {
			called++
			return &sampleResponse{GroupID: "G_FAIL"}, nil
		})
		require.Error(t, err)
		assert.False(t, isReplay)
		assert.Nil(t, res)
		assert.Equal(t, 0, called)

		ke := kerrors.FromError(err)
		require.NotNil(t, ke)
		assert.Equal(t, int32(http.StatusTooManyRequests), ke.Code)
	})

	t.Run("non-retryable failure prevents retry and replays original code", func(t *testing.T) {
		called := 0
		_, _, err := ExecuteJSON(ctx, store, "U1001", "CreateGroup", "key-bad-req", func(execCtx context.Context) (*sampleResponse, error) {
			called++
			return nil, kerrors.BadRequest("INVALID_PARAM", "invalid input")
		})
		require.Error(t, err)
		assert.Equal(t, 1, called)

		rec, ok := store.Get("U1001", "CreateGroup", "key-bad-req")
		require.True(t, ok)
		assert.Equal(t, StatusFail, rec.Status)
		assert.False(t, rec.Retryable)
		assert.Equal(t, http.StatusBadRequest, rec.ErrorCode)

		res, isReplay, err := ExecuteJSON(ctx, store, "U1001", "CreateGroup", "key-bad-req", func(execCtx context.Context) (*sampleResponse, error) {
			called++
			return &sampleResponse{GroupID: "G_SHOULD_NOT_RUN"}, nil
		})
		require.Error(t, err)
		assert.False(t, isReplay)
		assert.Nil(t, res)
		assert.Equal(t, 1, called)

		ke := kerrors.FromError(err)
		require.NotNil(t, ke)
		assert.Equal(t, int32(http.StatusBadRequest), ke.Code)
		assert.Equal(t, "IDEMPOTENCY_FAILED", ke.Reason)
	})

	t.Run("retryable failure (503) re-acquires and succeeds on retry", func(t *testing.T) {
		attempt := 0
		res1, replay1, err1 := ExecuteJSON(ctx, store, "U1001", "SendMessage", "key-retry", func(execCtx context.Context) (*sampleResponse, error) {
			attempt++
			return nil, kerrors.ServiceUnavailable("SERVER_BUSY", "db transient error")
		})
		require.Error(t, err1)
		assert.False(t, replay1)
		assert.Nil(t, res1)

		rec, ok := store.Get("U1001", "SendMessage", "key-retry")
		require.True(t, ok)
		assert.Equal(t, StatusFail, rec.Status)
		assert.True(t, rec.Retryable)
		assert.Equal(t, http.StatusServiceUnavailable, rec.ErrorCode)

		res2, replay2, err2 := ExecuteJSON(ctx, store, "U1001", "SendMessage", "key-retry", func(execCtx context.Context) (*sampleResponse, error) {
			attempt++
			return &sampleResponse{GroupID: "G_OK"}, nil
		})
		require.NoError(t, err2)
		assert.False(t, replay2)
		require.NotNil(t, res2)
		assert.Equal(t, "G_OK", res2.GroupID)
		assert.Equal(t, 2, attempt)

		res3, replay3, err3 := ExecuteJSON(ctx, store, "U1001", "SendMessage", "key-retry", func(execCtx context.Context) (*sampleResponse, error) {
			attempt++
			return &sampleResponse{GroupID: "G_NEVER"}, nil
		})
		require.NoError(t, err3)
		assert.True(t, replay3)
		require.NotNil(t, res3)
		assert.Equal(t, "G_OK", res3.GroupID)
		assert.Equal(t, 2, attempt)
	})
}

func TestExecuteJSON_BypassNilStoreAndEmptyKey(t *testing.T) {
	ctx := context.Background()

	t.Run("nil store executes fn directly", func(t *testing.T) {
		called := 0
		res, isReplay, err := ExecuteJSON(ctx, nil, "U1", "Op", "k1", func(context.Context) (*sampleResponse, error) {
			called++
			return &sampleResponse{GroupID: "G1"}, nil
		})
		require.NoError(t, err)
		assert.False(t, isReplay)
		require.NotNil(t, res)
		assert.Equal(t, "G1", res.GroupID)
		assert.Equal(t, 1, called)
	})

	t.Run("empty key bypasses store without persisting record", func(t *testing.T) {
		store := NewMemoryStore()
		called := 0
		for i := 0; i < 2; i++ {
			res, isReplay, err := ExecuteJSON(ctx, store, "U1", "OpenSession", "", func(context.Context) (*sampleResponse, error) {
				called++
				return &sampleResponse{GroupID: "S_NEW"}, nil
			})
			require.NoError(t, err)
			assert.False(t, isReplay)
			require.NotNil(t, res)
		}
		assert.Equal(t, 2, called)
		assert.Equal(t, 0, store.Len())
	})
}

func TestExecuteJSON_ReplayEdgeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("corrupt JSON replay returns explicit error instead of nil nil", func(t *testing.T) {
		store := NewMemoryStore()
		store.Seed(&Record{
			UserID:         "U1",
			Operation:      "Register",
			IdempotencyKey: "k-corrupt",
			Status:         StatusSuccess,
			Response:       []byte(`{"group_id": INVALID`),
		})

		res, isReplay, err := ExecuteJSON(ctx, store, "U1", "Register", "k-corrupt", func(context.Context) (*sampleResponse, error) {
			t.Fatal("fn must not execute on SUCCESS record")
			return nil, nil
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unmarshal idempotency response")
		assert.False(t, isReplay)
		assert.Nil(t, res)
	})

	t.Run("empty response replay returns non-nil zero-value pointer", func(t *testing.T) {
		store := NewMemoryStore()
		store.Seed(&Record{
			UserID:         "U1",
			Operation:      "ApplyGroup",
			IdempotencyKey: "k-empty",
			Status:         StatusSuccess,
			Response:       nil,
		})

		res, isReplay, err := ExecuteJSON(ctx, store, "U1", "ApplyGroup", "k-empty", func(context.Context) (*sampleResponse, error) {
			t.Fatal("fn must not execute on SUCCESS record")
			return nil, nil
		})
		require.NoError(t, err)
		assert.True(t, isReplay)
		require.NotNil(t, res)
		assert.Equal(t, sampleResponse{}, *res)
	})
}

func TestExecuteJSON_CancelledContextStillPersistsOutcome(t *testing.T) {
	t.Run("fn cancelled mid-flight still transitions row to retryable FAIL via WithoutCancel", func(t *testing.T) {
		store := NewMemoryStore()
		ctx, cancel := context.WithCancel(context.Background())

		res, isReplay, err := ExecuteJSON(ctx, store, "U1", "SendMessage", "k-cancel-fail", func(execCtx context.Context) (*sampleResponse, error) {
			cancel()
			return nil, context.DeadlineExceeded
		})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.False(t, isReplay)
		assert.Nil(t, res)

		rec, ok := store.Get("U1", "SendMessage", "k-cancel-fail")
		require.True(t, ok)
		assert.Equal(t, StatusFail, rec.Status)
		assert.True(t, rec.Retryable)
		assert.Equal(t, http.StatusGatewayTimeout, rec.ErrorCode)

		res2, replay2, err2 := ExecuteJSON(context.Background(), store, "U1", "SendMessage", "k-cancel-fail", func(execCtx context.Context) (*sampleResponse, error) {
			return &sampleResponse{GroupID: "G_RECOVERED"}, nil
		})
		require.NoError(t, err2)
		assert.False(t, replay2)
		require.NotNil(t, res2)
		assert.Equal(t, "G_RECOVERED", res2.GroupID)
	})

	t.Run("fn succeeds just as ctx cancels still persists SUCCESS via WithoutCancel", func(t *testing.T) {
		store := NewMemoryStore()
		ctx, cancel := context.WithCancel(context.Background())

		res, isReplay, err := ExecuteJSON(ctx, store, "U1", "CreateGroup", "k-cancel-ok", func(execCtx context.Context) (*sampleResponse, error) {
			cancel()
			return &sampleResponse{GroupID: "G_COMMITTED"}, nil
		})
		require.NoError(t, err)
		assert.False(t, isReplay)
		require.NotNil(t, res)
		assert.Equal(t, "G_COMMITTED", res.GroupID)

		rec, ok := store.Get("U1", "CreateGroup", "k-cancel-ok")
		require.True(t, ok)
		assert.Equal(t, StatusSuccess, rec.Status)

		var saved sampleResponse
		require.NoError(t, json.Unmarshal(rec.Response, &saved))
		assert.Equal(t, "G_COMMITTED", saved.GroupID)
	})
}

func TestMemoryStore_StaleProcessingLeaseTakeover(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	store := NewMemoryStore(
		WithProcessingLease(30*time.Second),
		WithClock(clock),
	)
	ctx := context.Background()

	rec1, err := store.Begin(ctx, "U1", "CreateGroup", "k-crash")
	require.NoError(t, err)
	assert.Equal(t, StatusProcessing, rec1.Status)

	advance(29 * time.Second)
	_, err = store.Begin(ctx, "U1", "CreateGroup", "k-crash")
	assert.ErrorIs(t, err, ErrProcessing)

	advance(1 * time.Second)
	const workers = 16
	var winners atomic.Int32
	var errs atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rec, bErr := store.Begin(ctx, "U1", "CreateGroup", "k-crash")
			if bErr == nil {
				assert.Equal(t, rec1.ID, rec.ID)
				assert.Equal(t, StatusProcessing, rec.Status)
				winners.Add(1)
			} else {
				assert.ErrorIs(t, bErr, ErrProcessing)
				errs.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	assert.Equal(t, int32(1), winners.Load(), "exactly one caller must win stale PROCESSING takeover")
	assert.Equal(t, int32(workers-1), errs.Load())

	payload, _ := json.Marshal(&sampleResponse{GroupID: "G_HEALED"})
	require.NoError(t, store.Complete(ctx, rec1.ID, payload))

	res, isReplay, err := ExecuteJSON(ctx, store, "U1", "CreateGroup", "k-crash", func(context.Context) (*sampleResponse, error) {
		t.Fatal("should replay after crash recovery completion")
		return nil, nil
	})
	require.NoError(t, err)
	assert.True(t, isReplay)
	require.NotNil(t, res)
	assert.Equal(t, "G_HEALED", res.GroupID)
}

func TestMemoryStore_ProcessingLeaseDisabledAndInvalidJSON(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	store := NewMemoryStore(
		WithProcessingLease(0),
		WithClock(func() time.Time { return now }),
	)
	ctx := context.Background()

	rec, err := store.Begin(ctx, "U1", "Op", "k-nolease")
	require.NoError(t, err)

	now = now.Add(2 * time.Hour)
	_, err = store.Begin(ctx, "U1", "Op", "k-nolease")
	assert.ErrorIs(t, err, ErrProcessing)

	err = store.Complete(ctx, rec.ID, []byte("not-json"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not valid JSON")
}
