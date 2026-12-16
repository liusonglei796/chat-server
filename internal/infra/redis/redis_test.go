package redis

import (
	"sync/atomic"
	"testing"
	"time"

	"chat_server/internal/infra/config"
)

func TestRouteStore_PoolAlignmentAndDefaults(t *testing.T) {
	if defaultRoutePoolSize != 35 {
		t.Fatalf("defaultRoutePoolSize = %d, want 35 (must match Redis PoolSize/MinIdleConns)", defaultRoutePoolSize)
	}

	opts := newRedisOptions(&config.RedisConfig{Host: "127.0.0.1", Port: 6379})
	if opts.PoolSize != defaultRoutePoolSize {
		t.Fatalf("Redis PoolSize = %d, want %d aligned with ants worker pool", opts.PoolSize, defaultRoutePoolSize)
	}
	if opts.MinIdleConns != defaultRoutePoolSize {
		t.Fatalf("Redis MinIdleConns = %d, want %d aligned with ants worker pool", opts.MinIdleConns, defaultRoutePoolSize)
	}

	rs := NewRouteStore(nil, 0)
	defer rs.Close()
	if got := rs.pool.Cap(); got != defaultRoutePoolSize {
		t.Fatalf("ants pool capacity = %d, want %d", got, defaultRoutePoolSize)
	}
}

func TestRouteStore_SubmitTask_OverloadFallsBackToSync(t *testing.T) {
	rs := NewRouteStore(nil, 1)
	defer rs.Close()

	started := make(chan struct{})
	release := make(chan struct{})
	rs.SubmitTask(func() {
		close(started)
		<-release
	})
	<-started

	var fallbackRan atomic.Bool
	done := make(chan struct{})
	go func() {
		rs.SubmitTask(func() {
			fallbackRan.Store(true)
		})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("SubmitTask blocked on full pool instead of falling back to synchronous execution")
	}
	if !fallbackRan.Load() {
		close(release)
		t.Fatal("expected overloaded SubmitTask to execute action synchronously")
	}
	close(release)
}

func TestRouteStore_SubmitTask_PanicRecoveredAndWorkerReused(t *testing.T) {
	rs := NewRouteStore(nil, 1)
	defer rs.Close()

	panicDone := make(chan struct{})
	rs.SubmitTask(func() {
		defer close(panicDone)
		panic("simulated route task panic")
	})

	select {
	case <-panicDone:
	case <-time.After(time.Second):
		t.Fatal("panicking task did not execute")
	}

	nextRan := make(chan struct{})
	rs.SubmitTask(func() {
		close(nextRan)
	})

	select {
	case <-nextRan:
	case <-time.After(time.Second):
		t.Fatal("ants worker pool stopped executing tasks after panic")
	}
}

func TestRouteStore_CloseAndNilSafety(t *testing.T) {
	var nilStore *RouteStore
	nilStore.Close()

	rs := NewRouteStore(nil, 1)
	rs.SubmitTask(nil)
	rs.Close()

	var ranAfterClose atomic.Bool
	rs.SubmitTask(func() {
		ranAfterClose.Store(true)
	})
	time.Sleep(20 * time.Millisecond)
	if ranAfterClose.Load() {
		t.Fatal("expected tasks submitted after Close() to be dropped instead of executed")
	}
}
