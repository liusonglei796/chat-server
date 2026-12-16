package connroute

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"chat_server/pkg/constants"
)

type fakeRouteStore struct {
	mu            sync.Mutex
	kv            map[string]string
	ttls          map[string]time.Duration
	evalFailCount map[string]int
	evalCalls     int
	expireCalls   int
	lastExpireCtx context.Context
	lastEvalCtx   context.Context
	deferTasks    bool
	pendingTasks  []func()
}

var _ Store = (*fakeRouteStore)(nil)

func newFakeRouteStore() *fakeRouteStore {
	return &fakeRouteStore{
		kv:            make(map[string]string),
		ttls:          make(map[string]time.Duration),
		evalFailCount: make(map[string]int),
	}
}

func (f *fakeRouteStore) Get(_ context.Context, key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.kv[key], nil
}

func (f *fakeRouteStore) Set(_ context.Context, key, value string, expiration time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kv[key] = value
	f.ttls[key] = expiration
	return nil
}

func (f *fakeRouteStore) Expire(ctx context.Context, key string, expiration time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expireCalls++
	f.lastExpireCtx = ctx
	f.ttls[key] = expiration
	return nil
}

func (f *fakeRouteStore) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.evalCalls++
	f.lastEvalCtx = ctx
	if len(keys) == 0 || len(args) == 0 {
		return int64(0), nil
	}
	key := keys[0]
	if f.evalFailCount[key] > 0 {
		f.evalFailCount[key]--
		return nil, errors.New("redis eval transient error")
	}
	if script == bindAndSwapScript {
		newAddr, _ := args[0].(string)
		prev := f.kv[key]
		f.kv[key] = newAddr
		if len(args) > 1 {
			if ms, ok := args[1].(int64); ok && ms > 0 {
				f.ttls[key] = time.Duration(ms) * time.Millisecond
			}
		}
		return prev, nil
	}
	expected, _ := args[0].(string)
	if cur, ok := f.kv[key]; ok && cur == expected {
		delete(f.kv, key)
		return int64(1), nil
	}
	return int64(0), nil
}

func (f *fakeRouteStore) SubmitTask(task func()) {
	f.mu.Lock()
	if f.deferTasks {
		f.pendingTasks = append(f.pendingTasks, task)
		f.mu.Unlock()
		return
	}
	f.mu.Unlock()
	task()
}

func (f *fakeRouteStore) flushTasks() int {
	executed := 0
	for {
		f.mu.Lock()
		if len(f.pendingTasks) == 0 {
			f.mu.Unlock()
			return executed
		}
		task := f.pendingTasks[0]
		f.pendingTasks = f.pendingTasks[1:]
		f.mu.Unlock()
		task()
		executed++
	}
}

type scheduledTask struct {
	delay time.Duration
	fn    func()
}

type fakeScheduler struct {
	mu    sync.Mutex
	tasks []scheduledTask
}

func (s *fakeScheduler) AfterFunc(d time.Duration, fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks = append(s.tasks, scheduledTask{delay: d, fn: fn})
}

func (s *fakeScheduler) DrainAll(maxSteps int) []time.Duration {
	var delays []time.Duration
	for i := 0; i < maxSteps; i++ {
		s.mu.Lock()
		if len(s.tasks) == 0 {
			s.mu.Unlock()
			break
		}
		t := s.tasks[0]
		s.tasks = s.tasks[1:]
		s.mu.Unlock()
		delays = append(delays, t.delay)
		t.fn()
	}
	return delays
}

func TestRouter_BindLookupRenewAndUnbindIfMatch(t *testing.T) {
	ctx := context.Background()
	fs := newFakeRouteStore()
	r := New(fs, WithTTL(90*time.Second))

	if !r.Enabled() {
		t.Fatal("expected router Enabled() == true")
	}
	if Key("U1") != constants.CacheKeyUserConn+"U1" {
		t.Fatalf("unexpected key %q", Key("U1"))
	}

	if err := r.Bind(ctx, "U1", "connector-1:8001"); err != nil {
		t.Fatalf("Bind failed: %v", err)
	}
	addr, err := r.Lookup(ctx, "U1")
	if err != nil || addr != "connector-1:8001" {
		t.Fatalf("Lookup got (%q, %v), want (connector-1:8001, nil)", addr, err)
	}
	if fs.ttls[Key("U1")] != 90*time.Second {
		t.Fatalf("expected ttl 90s, got %v", fs.ttls[Key("U1")])
	}

	r.RenewAsync("U1")
	if fs.expireCalls != 1 {
		t.Fatalf("expected 1 Expire call, got %d", fs.expireCalls)
	}

	deleted, err := r.UnbindIfMatch(ctx, "U1", "connector-other:8002")
	if err != nil || deleted {
		t.Fatalf("UnbindIfMatch mismatch got (%v, %v), want (false, nil)", deleted, err)
	}
	if addr, _ := r.Lookup(ctx, "U1"); addr != "connector-1:8001" {
		t.Fatalf("route should still exist, got %q", addr)
	}

	deleted, err = r.UnbindIfMatch(ctx, "U1", "connector-1:8001")
	if err != nil || !deleted {
		t.Fatalf("UnbindIfMatch match got (%v, %v), want (true, nil)", deleted, err)
	}
	if addr, _ := r.Lookup(ctx, "U1"); addr != "" {
		t.Fatalf("expected route deleted, still got %q", addr)
	}
}

func TestRouter_UnbindGuardShortCircuitsRetriesAndQueuedTasksOnReconnect(t *testing.T) {
	ctx := context.Background()

	t.Run("retry stage short-circuits on reconnect", func(t *testing.T) {
		fs := newFakeRouteStore()
		sched := &fakeScheduler{}

		var allowMu sync.Mutex
		allowUnbind := true

		r := New(
			fs,
			WithUnbindGuard(func(userId string) bool {
				allowMu.Lock()
				defer allowMu.Unlock()
				return allowUnbind
			}),
			WithAfterFunc(sched.AfterFunc),
			WithUnbindRetry(3, 50*time.Millisecond, time.Second),
		)

		if err := r.Bind(ctx, "U1", "connector-1:8001"); err != nil {
			t.Fatalf("Bind failed: %v", err)
		}
		fs.evalFailCount[Key("U1")] = 1

		r.UnbindIfMatchAsync("U1", "connector-1:8001")

		allowMu.Lock()
		allowUnbind = false
		allowMu.Unlock()

		delays := sched.DrainAll(5)
		if len(delays) != 1 || delays[0] != 50*time.Millisecond {
			t.Fatalf("expected 1 retry at 50ms, got %v", delays)
		}
		if fs.evalCalls != 1 {
			t.Fatalf("expected guard to short-circuit retry before hitting Redis, evalCalls=%d", fs.evalCalls)
		}
		if addr, _ := r.Lookup(ctx, "U1"); addr != "connector-1:8001" {
			t.Fatalf("expected reconnected route preserved, got %q", addr)
		}
	})

	t.Run("queued async task short-circuits on reconnect", func(t *testing.T) {
		fs := newFakeRouteStore()
		fs.deferTasks = true

		var allowMu sync.Mutex
		allowUnbind := true

		r := New(
			fs,
			WithUnbindGuard(func(userId string) bool {
				allowMu.Lock()
				defer allowMu.Unlock()
				return allowUnbind
			}),
		)

		if err := r.Bind(ctx, "U2", "connector-1:8001"); err != nil {
			t.Fatalf("Bind failed: %v", err)
		}
		r.UnbindIfMatchAsync("U2", "connector-1:8001")

		allowMu.Lock()
		allowUnbind = false
		allowMu.Unlock()

		if ran := fs.flushTasks(); ran != 1 {
			t.Fatalf("expected 1 queued task executed, got %d", ran)
		}
		if fs.evalCalls != 0 {
			t.Fatalf("expected guard to short-circuit queued task before Eval, evalCalls=%d", fs.evalCalls)
		}
		if addr, _ := r.Lookup(ctx, "U2"); addr != "connector-1:8001" {
			t.Fatalf("expected route preserved, got %q", addr)
		}
	})
}

func TestRouter_UnbindIfMatchAsync_ExponentialBackoffAndExhaustion(t *testing.T) {
	ctx := context.Background()
	fs := newFakeRouteStore()
	sched := &fakeScheduler{}
	r := New(
		fs,
		WithAfterFunc(sched.AfterFunc),
		WithUnbindRetry(3, 100*time.Millisecond, 250*time.Millisecond),
	)

	_ = r.Bind(ctx, "U1", "connector-1:8001")
	fs.evalFailCount[Key("U1")] = 2
	r.UnbindIfMatchAsync("U1", "connector-1:8001")

	delays := sched.DrainAll(10)
	want := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond}
	if len(delays) != len(want) || delays[0] != want[0] || delays[1] != want[1] {
		t.Fatalf("unexpected retry delays %v, want %v", delays, want)
	}
	if addr, _ := r.Lookup(ctx, "U1"); addr != "" {
		t.Fatalf("expected route deleted after retry recovery, got %q", addr)
	}

	_ = r.Bind(ctx, "U2", "connector-1:8001")
	fs.evalFailCount[Key("U2")] = 10
	r.UnbindIfMatchAsync("U2", "connector-1:8001")

	delays = sched.DrainAll(10)
	wantExhaust := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 250 * time.Millisecond}
	if len(delays) != len(wantExhaust) || delays[0] != wantExhaust[0] || delays[1] != wantExhaust[1] || delays[2] != wantExhaust[2] {
		t.Fatalf("unexpected exhaustion delays %v, want %v", delays, wantExhaust)
	}
}

func TestRouter_UnbindBatchIfMatchAsync(t *testing.T) {
	ctx := context.Background()
	fs := newFakeRouteStore()
	sched := &fakeScheduler{}
	r := New(fs, WithAfterFunc(sched.AfterFunc))

	_ = r.Bind(ctx, "U1", "connector-new:8002")
	_ = r.Bind(ctx, "U2", "connector-old:8001")
	_ = r.Bind(ctx, "U3", "connector-old:8001")

	r.UnbindBatchIfMatchAsync("connector-old:8001", []string{"", "U1", "U2", "U3"})

	if addr, _ := r.Lookup(ctx, "U1"); addr != "connector-new:8002" {
		t.Fatalf("expected U1 new route preserved, got %q", addr)
	}
	if addr, _ := r.Lookup(ctx, "U2"); addr != "" {
		t.Fatalf("expected U2 stale route deleted, got %q", addr)
	}
	if addr, _ := r.Lookup(ctx, "U3"); addr != "" {
		t.Fatalf("expected U3 stale route deleted, got %q", addr)
	}
}

func TestRouter_NilSafety(t *testing.T) {
	var nilRouter *Router
	if nilRouter.Enabled() {
		t.Fatal("nil router should not be enabled")
	}
	if err := nilRouter.Bind(context.Background(), "U1", "addr"); err != nil {
		t.Fatalf("nil Bind returned error: %v", err)
	}
	nilRouter.RenewAsync("U1")
	if addr, err := nilRouter.Lookup(context.Background(), "U1"); err != nil || addr != "" {
		t.Fatalf("nil Lookup got (%q, %v)", addr, err)
	}
	if deleted, err := nilRouter.UnbindIfMatch(context.Background(), "U1", "addr"); err != nil || deleted {
		t.Fatalf("nil UnbindIfMatch got (%v, %v)", deleted, err)
	}
	nilRouter.UnbindIfMatchAsync("U1", "addr")
	nilRouter.UnbindBatchIfMatchAsync("addr", []string{"U1"})

	emptyRouter := New(nil)
	if emptyRouter.Enabled() {
		t.Fatal("empty router should not be enabled")
	}
	if err := emptyRouter.Bind(context.Background(), "U1", "addr"); err != nil {
		t.Fatalf("empty Bind returned error: %v", err)
	}
	if addr, err := emptyRouter.Lookup(context.Background(), "U1"); err != nil || addr != "" {
		t.Fatalf("empty Lookup got (%q, %v)", addr, err)
	}
	if prev, err := nilRouter.BindAndSwap(context.Background(), "U1", "addr"); err != nil || prev != "" {
		t.Fatalf("nil BindAndSwap got (%q, %v)", prev, err)
	}
}

func TestRouter_BindAndSwap(t *testing.T) {
	ctx := context.Background()
	fs := newFakeRouteStore()
	r := New(fs, WithTTL(45*time.Second))

	prev1, err := r.BindAndSwap(ctx, "U10", "connector-1:8001")
	if err != nil || prev1 != "" {
		t.Fatalf("expected empty prev on first bind, got (%q, %v)", prev1, err)
	}
	if addr, _ := r.Lookup(ctx, "U10"); addr != "connector-1:8001" {
		t.Fatalf("expected connector-1:8001, got %q", addr)
	}

	prev2, err := r.BindAndSwap(ctx, "U10", "connector-2:8001")
	if err != nil || prev2 != "connector-1:8001" {
		t.Fatalf("expected prev connector-1:8001, got (%q, %v)", prev2, err)
	}
	if addr, _ := r.Lookup(ctx, "U10"); addr != "connector-2:8001" {
		t.Fatalf("expected connector-2:8001, got %q", addr)
	}
	if fs.ttls[Key("U10")] != 45*time.Second {
		t.Fatalf("expected 45s TTL, got %v", fs.ttls[Key("U10")])
	}
}

func TestRouter_DefaultsAndAsyncIndependentTimeoutContext(t *testing.T) {
	if DefaultTTL != 120*time.Second {
		t.Fatalf("DefaultTTL = %v, want 120s", DefaultTTL)
	}
	if DefaultOpTimeout != 2*time.Second {
		t.Fatalf("DefaultOpTimeout = %v, want 2s", DefaultOpTimeout)
	}

	fs := newFakeRouteStore()
	r := New(fs)

	before := time.Now()
	r.RenewAsync("U_async")
	if fs.lastExpireCtx == nil {
		t.Fatal("expected RenewAsync to pass a non-nil context to Expire")
	}
	deadline, hasDeadline := fs.lastExpireCtx.Deadline()
	if !hasDeadline {
		t.Fatal("expected RenewAsync context to carry an independent DefaultOpTimeout deadline")
	}
	if remaining := deadline.Sub(before); remaining <= 0 || remaining > DefaultOpTimeout+200*time.Millisecond {
		t.Fatalf("RenewAsync deadline delta = %v, want <= %v", remaining, DefaultOpTimeout)
	}

	before = time.Now()
	r.UnbindIfMatchAsync("U_async", "connector-1:8001")
	if fs.lastEvalCtx == nil {
		t.Fatal("expected UnbindIfMatchAsync to pass a non-nil context to Eval")
	}
	deadline, hasDeadline = fs.lastEvalCtx.Deadline()
	if !hasDeadline {
		t.Fatal("expected UnbindIfMatchAsync context to carry an independent DefaultOpTimeout deadline")
	}
	if remaining := deadline.Sub(before); remaining <= 0 || remaining > DefaultOpTimeout+200*time.Millisecond {
		t.Fatalf("UnbindIfMatchAsync deadline delta = %v, want <= %v", remaining, DefaultOpTimeout)
	}
}
