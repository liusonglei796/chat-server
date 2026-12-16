package biz

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	friendshippb "chat_server/api/gen/friendship"
	userpb "chat_server/api/gen/user"
	"chat_server/internal/infra/connroute"
	"chat_server/internal/infra/grpc_client"
	"chat_server/internal/infra/idempotency"
	"chat_server/pkg/constants"
	"chat_server/pkg/enum/apply/apply_status"
	"chat_server/pkg/enum/friendship/friendship_status"
	"chat_server/pkg/enum/user/user_status"
)

type fakeFriendApplyStore struct {
	mu      sync.Mutex
	applies map[string]*FriendApply
	byUuid  map[string]*FriendApply
}

func newFakeFriendApplyStore() *fakeFriendApplyStore {
	return &fakeFriendApplyStore{
		applies: make(map[string]*FriendApply),
		byUuid:  make(map[string]*FriendApply),
	}
}

func (f *fakeFriendApplyStore) putLocked(a *FriendApply) {
	cpy := *a
	key := cpy.ApplicantId + ":" + cpy.FriendId
	if old, ok := f.applies[key]; ok {
		delete(f.byUuid, old.Uuid)
	}
	f.applies[key] = &cpy
	f.byUuid[cpy.Uuid] = &cpy
}

func (f *fakeFriendApplyStore) seed(a *FriendApply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putLocked(a)
}

func (f *fakeFriendApplyStore) get(applicantId, friendId string) *FriendApply {
	f.mu.Lock()
	defer f.mu.Unlock()
	if a, ok := f.applies[applicantId+":"+friendId]; ok {
		cpy := *a
		return &cpy
	}
	return nil
}

func (f *fakeFriendApplyStore) FindByApplicantIdAndFriendId(_ context.Context, applicantId, friendId string) (*FriendApply, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if a, ok := f.applies[applicantId+":"+friendId]; ok {
		cpy := *a
		return &cpy, nil
	}
	return nil, kerrors.NotFound("DB_NOT_FOUND", "申请记录不存在")
}

func (f *fakeFriendApplyStore) FindByFriendIdPendingPaged(_ context.Context, friendId string, page, pageSize int) ([]FriendApply, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var pending []FriendApply
	for _, a := range f.applies {
		if a.FriendId == friendId && a.Status == apply_status.PENDING {
			pending = append(pending, *a)
		}
	}
	total := int64(len(pending))
	start := (page - 1) * pageSize
	if start >= len(pending) {
		return []FriendApply{}, total, nil
	}
	end := start + pageSize
	if end > len(pending) {
		end = len(pending)
	}
	return pending[start:end], total, nil
}

func (f *fakeFriendApplyStore) CreateApply(_ context.Context, apply *FriendApply) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := apply.ApplicantId + ":" + apply.FriendId
	if _, exists := f.applies[key]; exists {
		return ErrDuplicateKey
	}
	f.putLocked(apply)
	return nil
}

func (f *fakeFriendApplyStore) Update(_ context.Context, apply *FriendApply) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putLocked(apply)
	return nil
}

func (f *fakeFriendApplyStore) UpdateWithVersion(_ context.Context, apply *FriendApply, expectedVersion int32) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := apply.ApplicantId + ":" + apply.FriendId
	cur, ok := f.applies[key]
	if !ok || cur.Version != expectedVersion {
		return false, nil
	}
	updated := *apply
	updated.Version = expectedVersion + 1
	f.putLocked(&updated)
	return true, nil
}

func (f *fakeFriendApplyStore) UpdateStatusIfPending(_ context.Context, uuid string, toStatus int8, expectedVersion int32) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.byUuid[uuid]
	if !ok || a.Status != apply_status.PENDING || a.Version != expectedVersion {
		return false, nil
	}
	a.Status = toStatus
	a.Version++
	return true, nil
}

func (f *fakeFriendApplyStore) SoftDelete(_ context.Context, applicantId, friendId string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := applicantId + ":" + friendId
	if old, ok := f.applies[key]; ok {
		delete(f.byUuid, old.Uuid)
		delete(f.applies, key)
	}
	return nil
}

func (f *fakeFriendApplyStore) SoftDeleteByUsers(_ context.Context, userUuids []string) error {
	return nil
}

type failingUpsertStore struct {
	*mockFriendshipStore
	upsertErr error
}

func (f *failingUpsertStore) UpsertFriendship(ctx context.Context, fs *Friendship) error {
	if f.upsertErr != nil {
		return f.upsertErr
	}
	return f.mockFriendshipStore.UpsertFriendship(ctx, fs)
}

type friendRollbackTx struct {
	mu      sync.Mutex
	called  int
	fsStore *mockFriendshipStore
	aStore  *fakeFriendApplyStore
}

func (t *friendRollbackTx) InTx(ctx context.Context, fn func(ctx context.Context) error) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.called++

	fsSnap := make(map[string]Friendship, len(t.fsStore.relations))
	t.fsStore.mu.Lock()
	for k, v := range t.fsStore.relations {
		fsSnap[k] = *v
	}
	t.fsStore.mu.Unlock()

	aSnap := make(map[string]FriendApply, len(t.aStore.applies))
	t.aStore.mu.Lock()
	for k, v := range t.aStore.applies {
		aSnap[k] = *v
	}
	t.aStore.mu.Unlock()

	err := fn(ctx)
	if err != nil {
		t.fsStore.mu.Lock()
		t.fsStore.relations = make(map[string]*Friendship, len(fsSnap))
		for k, v := range fsSnap {
			cpy := v
			t.fsStore.relations[k] = &cpy
		}
		t.fsStore.mu.Unlock()

		t.aStore.mu.Lock()
		t.aStore.applies = make(map[string]*FriendApply, len(aSnap))
		t.aStore.byUuid = make(map[string]*FriendApply, len(aSnap))
		for _, v := range aSnap {
			cpy := v
			t.aStore.putLocked(&cpy)
		}
		t.aStore.mu.Unlock()
	}
	return err
}

type fakeConnCache struct {
	mu     sync.Mutex
	values map[string]string
}

var _ connroute.Store = (*fakeConnCache)(nil)

func (c *fakeConnCache) Get(_ context.Context, key string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.values[key], nil
}

func (c *fakeConnCache) Set(_ context.Context, key, value string, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.values == nil {
		c.values = make(map[string]string)
	}
	c.values[key] = value
	return nil
}

func (c *fakeConnCache) Expire(_ context.Context, _ string, _ time.Duration) error { return nil }

func (c *fakeConnCache) Eval(_ context.Context, _ string, _ []string, _ ...any) (any, error) {
	return int64(0), nil
}

func (c *fakeConnCache) SubmitTask(action func()) {
	if action != nil {
		action()
	}
}

type mockApplyUserClient struct {
	userpb.UserServiceClient
	statuses map[string]int32
	users    []*userpb.PublicUserInfo
}

func (m *mockApplyUserClient) GetUserStatus(_ context.Context, req *userpb.GetUserStatusRequest, _ ...grpc.CallOption) (*userpb.GetUserStatusResponse, error) {
	if st, ok := m.statuses[req.UserId]; ok {
		return &userpb.GetUserStatusResponse{Status: st}, nil
	}
	return nil, status.Error(codes.NotFound, "user not found")
}

func (m *mockApplyUserClient) BatchGetPublicUserInfo(_ context.Context, _ *userpb.BatchGetPublicUserInfoRequest, _ ...grpc.CallOption) (*userpb.BatchGetPublicUserInfoResponse, error) {
	return &userpb.BatchGetPublicUserInfoResponse{Users: m.users}, nil
}

type pushedNotice struct {
	addr         string
	targetUserId string
	msgUuid      string
	payload      []byte
}

func TestFriendshipUsecase_ApplyFriend_Validation_And_ReapplyCAS(t *testing.T) {
	ctx := context.Background()
	oldUserClient := grpc_client.UserClient
	grpc_client.UserClient = &mockApplyUserClient{
		statuses: map[string]int32{
			"U_TARGET":  int32(user_status.NORMAL),
			"U_FRIEND":  int32(user_status.NORMAL),
			"U_BLOCKER": int32(user_status.NORMAL),
			"U_DISABLE": int32(user_status.DISABLE),
		},
	}
	defer func() {
		grpc_client.UserClient = oldUserClient
	}()

	fsStore := newMockFriendshipStore()
	fsStore.relations["U_ME:U_FRIEND"] = &Friendship{UserId: "U_ME", FriendId: "U_FRIEND", Status: friendship_status.NORMAL, Version: 1}
	fsStore.relations["U_FRIEND:U_ME"] = &Friendship{UserId: "U_FRIEND", FriendId: "U_ME", Status: friendship_status.NORMAL, Version: 1}
	fsStore.relations["U_ME:U_BLOCKER"] = &Friendship{UserId: "U_ME", FriendId: "U_BLOCKER", Status: friendship_status.BLOCKED_BY, Version: 1}
	fsStore.relations["U_BLOCKER:U_ME"] = &Friendship{UserId: "U_BLOCKER", FriendId: "U_ME", Status: friendship_status.BLOCKED, Version: 1}

	aStore := newFakeFriendApplyStore()
	idempStore := idempotency.NewMemoryStore()
	tx := &friendRollbackTx{fsStore: fsStore, aStore: aStore}
	uc := NewFriendshipUsecase(tx, nil, fsStore, aStore, nil, idempStore)

	if err := uc.ApplyFriend(ctx, "U_ME", ApplyFriendRequest{FriendId: ""}); !friendshippb.IsInvalidParam(err) {
		t.Fatalf("expected InvalidParam for empty friendId, got %v", err)
	}
	if err := uc.ApplyFriend(ctx, "U_ME", ApplyFriendRequest{FriendId: "U_ME"}); !friendshippb.IsCannotApplySelf(err) {
		t.Fatalf("expected CannotApplySelf, got %v", err)
	}
	if err := uc.ApplyFriend(ctx, "U_ME", ApplyFriendRequest{FriendId: "U_MISSING"}); !friendshippb.IsUserNotFound(err) {
		t.Fatalf("expected UserNotFound, got %v", err)
	}
	if err := uc.ApplyFriend(ctx, "U_ME", ApplyFriendRequest{FriendId: "U_DISABLE"}); !friendshippb.IsInvalidParam(err) {
		t.Fatalf("expected InvalidParam for disabled user, got %v", err)
	}
	if err := uc.ApplyFriend(ctx, "U_ME", ApplyFriendRequest{FriendId: "U_FRIEND"}); !friendshippb.IsAlreadyFriends(err) {
		t.Fatalf("expected AlreadyFriends, got %v", err)
	}
	if err := uc.ApplyFriend(ctx, "U_ME", ApplyFriendRequest{FriendId: "U_BLOCKER"}); !friendshippb.IsBlockedByUser(err) {
		t.Fatalf("expected BlockedByUser, got %v", err)
	}
	if idempStore.Len() != 0 {
		t.Fatalf("expected 0 idempotency records for empty ClientToken calls, got %d", idempStore.Len())
	}

	if err := uc.ApplyFriend(ctx, "U_ME", ApplyFriendRequest{FriendId: "U_TARGET", Message: "你好", ClientToken: "ftok-1"}); err != nil {
		t.Fatalf("ApplyFriend failed: %v", err)
	}
	first := aStore.get("U_ME", "U_TARGET")
	if first == nil || first.Status != apply_status.PENDING || first.Version != 1 || first.Message != "你好" {
		t.Fatalf("unexpected apply after create: %+v", first)
	}
	if tx.called != 1 {
		t.Fatalf("expected 1 tx call after initial apply, got %d", tx.called)
	}
	rec, ok := idempStore.Get("U_ME", "ApplyFriend", "ftok-1")
	if !ok || rec.Status != idempotency.StatusSuccess {
		t.Fatalf("expected SUCCESS idempotency record for ftok-1, got ok=%v rec=%+v", ok, rec)
	}
	if err := uc.ApplyFriend(ctx, "U_ME", ApplyFriendRequest{FriendId: "U_TARGET", Message: "重放消息", ClientToken: "ftok-1"}); err != nil {
		t.Fatalf("idempotent replay failed: %v", err)
	}
	if cur := aStore.get("U_ME", "U_TARGET"); cur.Version != 1 || cur.Message != "你好" {
		t.Fatalf("expected replay to keep apply untouched, got %+v", cur)
	}
	if tx.called != 1 {
		t.Fatalf("expected replay not to invoke tx again, got %d", tx.called)
	}

	if err := uc.RefuseFriendApply(ctx, "U_TARGET", "U_ME"); err != nil {
		t.Fatalf("RefuseFriendApply failed: %v", err)
	}
	afterRefuse := aStore.get("U_ME", "U_TARGET")
	if afterRefuse.Status != apply_status.REFUSE || afterRefuse.Version != 2 {
		t.Fatalf("expected REFUSE v2, got %+v", afterRefuse)
	}
	if err := uc.ApplyFriend(ctx, "U_ME", ApplyFriendRequest{FriendId: "U_TARGET", Message: "重新申请"}); err != nil {
		t.Fatalf("re-apply after refuse failed: %v", err)
	}
	afterReapply := aStore.get("U_ME", "U_TARGET")
	if afterReapply.Status != apply_status.PENDING || afterReapply.Version != 3 || afterReapply.Message != "重新申请" {
		t.Fatalf("expected PENDING v3 with updated message, got %+v", afterReapply)
	}
	if afterReapply.Uuid == afterRefuse.Uuid {
		t.Fatalf("expected Uuid rotation on re-apply, still %s", afterReapply.Uuid)
	}
	if tx.called != 2 {
		t.Fatalf("expected empty ClientToken re-apply to execute tx, got %d", tx.called)
	}
	if err := uc.ApplyFriend(ctx, "U_ME", ApplyFriendRequest{FriendId: "U_TARGET", Message: "无令牌再次申请"}); err != nil {
		t.Fatalf("second empty ClientToken apply failed: %v", err)
	}
	afterEmptyRetry := aStore.get("U_ME", "U_TARGET")
	if afterEmptyRetry.Status != apply_status.PENDING || afterEmptyRetry.Version != 4 || afterEmptyRetry.Message != "无令牌再次申请" {
		t.Fatalf("expected empty ClientToken retry to bypass idempotency and update to v4, got %+v", afterEmptyRetry)
	}
	if tx.called != 3 {
		t.Fatalf("expected second empty ClientToken apply to invoke tx again, got %d", tx.called)
	}
	if idempStore.Len() != 1 {
		t.Fatalf("expected empty ClientToken calls not to create idempotency records, got %d", idempStore.Len())
	}

	if err := uc.BlockFriendApply(ctx, "U_TARGET", "U_ME"); err != nil {
		t.Fatalf("BlockFriendApply failed: %v", err)
	}
	if err := uc.ApplyFriend(ctx, "U_ME", ApplyFriendRequest{FriendId: "U_TARGET", Message: "尝试绕过"}); !friendshippb.IsBlockedByUser(err) {
		t.Fatalf("expected BlockedByUser, got %v", err)
	}
}

func TestFriendshipUsecase_ApplyFriend_SilentReadd_NoPush(t *testing.T) {
	ctx := context.Background()
	oldUserClient := grpc_client.UserClient
	grpc_client.UserClient = &mockApplyUserClient{
		statuses: map[string]int32{"U_TARGET": int32(user_status.NORMAL)},
	}
	defer func() {
		grpc_client.UserClient = oldUserClient
	}()

	var pushMu sync.Mutex
	var pushes []pushedNotice
	oldPush := pushToConnectorFn
	pushToConnectorFn = func(_ context.Context, addr, targetUserId, msgUuid string, payload []byte) error {
		pushMu.Lock()
		defer pushMu.Unlock()
		pushes = append(pushes, pushedNotice{addr: addr, targetUserId: targetUserId, msgUuid: msgUuid, payload: payload})
		return nil
	}
	defer func() {
		pushToConnectorFn = oldPush
	}()

	fsStore := newMockFriendshipStore()
	fsStore.relations["U_TARGET:U_ME"] = &Friendship{UserId: "U_TARGET", FriendId: "U_ME", Status: friendship_status.NORMAL, Version: 1}
	aStore := newFakeFriendApplyStore()
	cache := &fakeConnCache{values: map[string]string{
		constants.CacheKeyUserConn + "U_TARGET": "connector-1:50057",
		constants.CacheKeyUserConn + "U_ME":     "connector-1:50057",
	}}
	tx := &friendRollbackTx{fsStore: fsStore, aStore: aStore}
	uc := NewFriendshipUsecase(tx, nil, fsStore, aStore, cache, nil)

	if err := uc.ApplyFriend(ctx, "U_ME", ApplyFriendRequest{FriendId: "U_TARGET"}); err != nil {
		t.Fatalf("silent re-add ApplyFriend failed: %v", err)
	}
	if ab, ok := fsStore.relations["U_ME:U_TARGET"]; !ok || ab.Status != friendship_status.NORMAL {
		t.Fatalf("expected U_ME:U_TARGET restored to NORMAL, got %+v", ab)
	}
	if aStore.get("U_ME", "U_TARGET") != nil {
		t.Fatal("expected no friend_apply created on silent re-add")
	}
	if len(pushes) != 0 {
		t.Fatalf("expected ZERO WS push notifications on silent re-add, got %d", len(pushes))
	}
}

func TestFriendshipUsecase_PassFriendApply_AtomicTx_Push_Rollback_And_Concurrent(t *testing.T) {
	ctx := context.Background()
	oldUserClient := grpc_client.UserClient
	grpc_client.UserClient = &mockApplyUserClient{
		statuses: map[string]int32{
			"U_APP":     int32(user_status.NORMAL),
			"U_DISABLE": int32(user_status.DISABLE),
		},
	}
	defer func() {
		grpc_client.UserClient = oldUserClient
	}()

	t.Run("happy path: single local tx establishes bidirectional friendship and pushes WS notice to applicant", func(t *testing.T) {
		var pushMu sync.Mutex
		var pushes []pushedNotice
		oldPush := pushToConnectorFn
		pushToConnectorFn = func(_ context.Context, addr, targetUserId, msgUuid string, payload []byte) error {
			pushMu.Lock()
			defer pushMu.Unlock()
			pushes = append(pushes, pushedNotice{addr: addr, targetUserId: targetUserId, msgUuid: msgUuid, payload: payload})
			return nil
		}
		defer func() {
			pushToConnectorFn = oldPush
		}()

		fsStore := newMockFriendshipStore()
		aStore := newFakeFriendApplyStore()
		aStore.seed(&FriendApply{
			Uuid:        "A_PASS_1",
			ApplicantId: "U_APP",
			FriendId:    "U_TARGET",
			Status:      apply_status.PENDING,
			Version:     1,
		})
		cache := &fakeConnCache{values: map[string]string{
			constants.CacheKeyUserConn + "U_APP": "connector-1:50057",
		}}
		tx := &friendRollbackTx{fsStore: fsStore, aStore: aStore}
		uc := NewFriendshipUsecase(tx, nil, fsStore, aStore, cache, nil)

		if err := uc.PassFriendApply(ctx, "U_TARGET", "U_APP"); err != nil {
			t.Fatalf("PassFriendApply failed: %v", err)
		}
		if tx.called != 1 {
			t.Fatalf("expected single local tx, got %d", tx.called)
		}
		app := aStore.get("U_APP", "U_TARGET")
		if app.Status != apply_status.AGREE || app.Version != 2 {
			t.Fatalf("expected AGREE v2, got %+v", app)
		}
		if fsStore.relations["U_TARGET:U_APP"] == nil || fsStore.relations["U_APP:U_TARGET"] == nil {
			t.Fatalf("expected bidirectional friendship established, got %+v", fsStore.relations)
		}
		if len(pushes) != 1 {
			t.Fatalf("expected 1 WS push notice, got %d", len(pushes))
		}
		p := pushes[0]
		if p.addr != "connector-1:50057" || p.targetUserId != "U_APP" || !strings.HasPrefix(p.msgUuid, "FRND_PASS_") {
			t.Fatalf("unexpected push metadata: %+v", p)
		}
		var notice map[string]string
		if err := json.Unmarshal(p.payload, &notice); err != nil {
			t.Fatalf("unmarshal push payload failed: %v", err)
		}
		if notice["type"] != "system" || notice["event"] != "friend_apply_passed" || notice["user_id"] != "U_TARGET" || notice["friend_id"] != "U_APP" {
			t.Fatalf("unexpected push JSON payload: %+v", notice)
		}

		if err := uc.PassFriendApply(ctx, "U_TARGET", "U_APP"); err != nil {
			t.Fatalf("repeat PassFriendApply failed: %v", err)
		}
		if tx.called != 1 || len(pushes) != 1 {
			t.Fatalf("expected no duplicate tx/push on retry: tx=%d pushes=%d", tx.called, len(pushes))
		}
	})

	t.Run("tx failure rolls back apply status and suppresses WS push", func(t *testing.T) {
		var pushCount int
		oldPush := pushToConnectorFn
		pushToConnectorFn = func(_ context.Context, _, _, _ string, _ []byte) error {
			pushCount++
			return nil
		}
		defer func() {
			pushToConnectorFn = oldPush
		}()

		baseStore := newMockFriendshipStore()
		failStore := &failingUpsertStore{mockFriendshipStore: baseStore, upsertErr: errors.New("db write failed")}
		aStore := newFakeFriendApplyStore()
		aStore.seed(&FriendApply{
			Uuid:        "A_FAIL_1",
			ApplicantId: "U_APP",
			FriendId:    "U_TARGET",
			Status:      apply_status.PENDING,
			Version:     1,
		})
		cache := &fakeConnCache{values: map[string]string{
			constants.CacheKeyUserConn + "U_APP": "connector-1:50057",
		}}
		tx := &friendRollbackTx{fsStore: baseStore, aStore: aStore}
		uc := NewFriendshipUsecase(tx, nil, failStore, aStore, cache, nil)

		if err := uc.PassFriendApply(ctx, "U_TARGET", "U_APP"); err == nil {
			t.Fatal("expected error when friendship upsert fails, got nil")
		}
		app := aStore.get("U_APP", "U_TARGET")
		if app.Status != apply_status.PENDING || app.Version != 1 {
			t.Fatalf("expected apply rolled back to PENDING v1, got %+v", app)
		}
		if pushCount != 0 {
			t.Fatalf("expected 0 WS pushes on tx rollback, got %d", pushCount)
		}
	})

	t.Run("concurrent approvals succeed idempotently with exactly one WS push", func(t *testing.T) {
		var pushMu sync.Mutex
		var pushCount int
		oldPush := pushToConnectorFn
		pushToConnectorFn = func(_ context.Context, _, _, _ string, _ []byte) error {
			pushMu.Lock()
			pushCount++
			pushMu.Unlock()
			return nil
		}
		defer func() {
			pushToConnectorFn = oldPush
		}()

		fsStore := newMockFriendshipStore()
		aStore := newFakeFriendApplyStore()
		aStore.seed(&FriendApply{
			Uuid:        "A_CONC_1",
			ApplicantId: "U_APP",
			FriendId:    "U_TARGET",
			Status:      apply_status.PENDING,
			Version:     1,
		})
		cache := &fakeConnCache{values: map[string]string{
			constants.CacheKeyUserConn + "U_APP": "connector-1:50057",
		}}
		tx := &friendRollbackTx{fsStore: fsStore, aStore: aStore}
		uc := NewFriendshipUsecase(tx, nil, fsStore, aStore, cache, nil)

		var wg sync.WaitGroup
		errs := make([]error, 2)
		wg.Add(2)
		for i := 0; i < 2; i++ {
			go func(idx int) {
				defer wg.Done()
				errs[idx] = uc.PassFriendApply(ctx, "U_TARGET", "U_APP")
			}(i)
		}
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Fatalf("goroutine %d failed: %v", i, err)
			}
		}
		app := aStore.get("U_APP", "U_TARGET")
		if app.Status != apply_status.AGREE || app.Version != 2 {
			t.Fatalf("expected AGREE v2, got %+v", app)
		}
		if pushCount != 1 {
			t.Fatalf("expected exactly 1 WS push across concurrent approvals, got %d", pushCount)
		}
	})

	t.Run("not found and invalid applicant status", func(t *testing.T) {
		aStore := newFakeFriendApplyStore()
		aStore.seed(&FriendApply{Uuid: "A_DIS", ApplicantId: "U_DISABLE", FriendId: "U_TARGET", Status: apply_status.PENDING, Version: 1})
		uc := NewFriendshipUsecase(nil, nil, newMockFriendshipStore(), aStore, nil, nil)

		if err := uc.PassFriendApply(ctx, "U_TARGET", "U_MISSING"); !friendshippb.IsApplyNotFound(err) {
			t.Fatalf("expected ApplyNotFound, got %v", err)
		}
		if err := uc.PassFriendApply(ctx, "U_TARGET", "U_DISABLE"); !friendshippb.IsInvalidParam(err) {
			t.Fatalf("expected InvalidParam for disabled applicant, got %v", err)
		}
	})
}

func TestFriendshipUsecase_RefuseAndBlockFriendApply_StateMachine(t *testing.T) {
	ctx := context.Background()

	setup := func(initialStatus int8) (*FriendshipUsecase, *fakeFriendApplyStore) {
		aStore := newFakeFriendApplyStore()
		aStore.seed(&FriendApply{
			Uuid:        "A_SM_1",
			ApplicantId: "U_APP",
			FriendId:    "U_TARGET",
			Status:      initialStatus,
			Version:     1,
		})
		uc := NewFriendshipUsecase(nil, nil, newMockFriendshipStore(), aStore, nil, nil)
		return uc, aStore
	}

	t.Run("refuse pending -> idempotent retry -> block fails", func(t *testing.T) {
		uc, aStore := setup(apply_status.PENDING)
		if err := uc.RefuseFriendApply(ctx, "U_TARGET", "U_APP"); err != nil {
			t.Fatalf("RefuseFriendApply failed: %v", err)
		}
		if aStore.get("U_APP", "U_TARGET").Status != apply_status.REFUSE {
			t.Fatal("expected REFUSE status")
		}
		if err := uc.RefuseFriendApply(ctx, "U_TARGET", "U_APP"); err != nil {
			t.Fatalf("repeat RefuseFriendApply should heal idempotently, got %v", err)
		}
		if err := uc.BlockFriendApply(ctx, "U_TARGET", "U_APP"); !friendshippb.IsApplyAlreadyProcessed(err) {
			t.Fatalf("expected ApplyAlreadyProcessed, got %v", err)
		}
	})

	t.Run("block pending -> idempotent retry -> refuse fails", func(t *testing.T) {
		uc, aStore := setup(apply_status.PENDING)
		if err := uc.BlockFriendApply(ctx, "U_TARGET", "U_APP"); err != nil {
			t.Fatalf("BlockFriendApply failed: %v", err)
		}
		if aStore.get("U_APP", "U_TARGET").Status != apply_status.BLOCKED {
			t.Fatal("expected BLOCKED status")
		}
		if err := uc.BlockFriendApply(ctx, "U_TARGET", "U_APP"); err != nil {
			t.Fatalf("repeat BlockFriendApply should heal idempotently, got %v", err)
		}
		if err := uc.RefuseFriendApply(ctx, "U_TARGET", "U_APP"); !friendshippb.IsApplyAlreadyProcessed(err) {
			t.Fatalf("expected ApplyAlreadyProcessed, got %v", err)
		}
	})

	t.Run("consistent ApplyNotFound for missing apply", func(t *testing.T) {
		uc, _ := setup(apply_status.PENDING)
		if err := uc.RefuseFriendApply(ctx, "U_TARGET", "U_NONE"); !friendshippb.IsApplyNotFound(err) {
			t.Fatalf("expected ApplyNotFound on refuse, got %v", err)
		}
		if err := uc.BlockFriendApply(ctx, "U_TARGET", "U_NONE"); !friendshippb.IsApplyNotFound(err) {
			t.Fatalf("expected ApplyNotFound on block, got %v", err)
		}
	})
}

func TestFriendshipUsecase_GetFriendApplyList(t *testing.T) {
	ctx := context.Background()
	oldUserClient := grpc_client.UserClient
	grpc_client.UserClient = &mockApplyUserClient{
		users: []*userpb.PublicUserInfo{
			{Uuid: "U_1", Nickname: "Alice", Avatar: "a1.png"},
			{Uuid: "U_2", Nickname: "Bob", Avatar: "a2.png"},
		},
	}
	defer func() {
		grpc_client.UserClient = oldUserClient
	}()

	aStore := newFakeFriendApplyStore()
	aStore.seed(&FriendApply{Uuid: "A1", ApplicantId: "U_1", FriendId: "U_ME", Status: apply_status.PENDING, Message: "加个好友", Version: 1})
	aStore.seed(&FriendApply{Uuid: "A2", ApplicantId: "U_2", FriendId: "U_ME", Status: apply_status.PENDING, Message: "", Version: 1})
	aStore.seed(&FriendApply{Uuid: "A3", ApplicantId: "U_3", FriendId: "U_ME", Status: apply_status.AGREE, Message: "done", Version: 2})

	uc := NewFriendshipUsecase(nil, nil, newMockFriendshipStore(), aStore, nil, nil)
	rsp, err := uc.GetFriendApplyList(ctx, "U_ME", 0, 0)
	if err != nil {
		t.Fatalf("GetFriendApplyList failed: %v", err)
	}
	if rsp.Total != 2 || len(rsp.List) != 2 {
		t.Fatalf("expected 2 pending applies, got total=%d len=%d", rsp.Total, len(rsp.List))
	}
	msgs := make(map[string]string, 2)
	for _, item := range rsp.List {
		msgs[item.ApplicantId] = item.Message
	}
	if msgs["U_1"] != "加个好友" || msgs["U_2"] != "" {
		t.Fatalf("unexpected raw messages: %+v", msgs)
	}
}

type casFallbackErrFriendApplyStore struct {
	*fakeFriendApplyStore
	findCalls int
	secondErr error
}

func (s *casFallbackErrFriendApplyStore) FindByApplicantIdAndFriendId(ctx context.Context, applicantId, friendId string) (*FriendApply, error) {
	s.findCalls++
	if s.findCalls >= 2 && s.secondErr != nil {
		return nil, s.secondErr
	}
	return s.fakeFriendApplyStore.FindByApplicantIdAndFriendId(ctx, applicantId, friendId)
}

func (s *casFallbackErrFriendApplyStore) UpdateStatusIfPending(_ context.Context, _ string, _ int8, _ int32) (bool, error) {
	return false, nil
}

func TestFriendshipUsecase_CASFallbackTransientDBErrorReturnsServerBusy(t *testing.T) {
	ctx := context.Background()
	base := newFakeFriendApplyStore()
	base.seed(&FriendApply{
		Uuid:        "A_TRANSIENT",
		ApplicantId: "U_APP",
		FriendId:    "U_TARGET",
		Status:      apply_status.PENDING,
		Version:     1,
	})
	store := &casFallbackErrFriendApplyStore{
		fakeFriendApplyStore: base,
		secondErr:            errors.New("mysql connection reset"),
	}
	uc := NewFriendshipUsecase(nil, nil, newMockFriendshipStore(), store, nil, nil)

	err := uc.RefuseFriendApply(ctx, "U_TARGET", "U_APP")
	if !friendshippb.IsServerBusy(err) {
		t.Fatalf("expected 503 ServerBusy on transient DB error during CAS fallback, got: %v", err)
	}
	if friendshippb.IsApplyNotFound(err) {
		t.Fatalf("transient DB error must not be masked as ApplyNotFound: %v", err)
	}
}

type firstDirDupStore struct {
	*mockFriendshipStore
	calls int
}

func (s *firstDirDupStore) UpsertFriendship(ctx context.Context, fs *Friendship) error {
	s.calls++
	if s.calls == 1 {
		return ErrDuplicateKey
	}
	return s.mockFriendshipStore.UpsertFriendship(ctx, fs)
}

func TestFriendshipUsecase_PassFriendApply_FirstDirectionDuplicateStillWritesSecond(t *testing.T) {
	ctx := context.Background()
	oldUserClient := grpc_client.UserClient
	grpc_client.UserClient = &mockApplyUserClient{
		statuses: map[string]int32{"U_B": int32(user_status.NORMAL)},
	}
	defer func() {
		grpc_client.UserClient = oldUserClient
	}()

	baseFS := newMockFriendshipStore()
	baseFS.relations["U_A:U_B"] = &Friendship{UserId: "U_A", FriendId: "U_B", Status: friendship_status.NORMAL, Version: 1}
	dupStore := &firstDirDupStore{mockFriendshipStore: baseFS}

	aStore := newFakeFriendApplyStore()
	aStore.seed(&FriendApply{
		Uuid:        "A_DUP_DIR",
		ApplicantId: "U_B",
		FriendId:    "U_A",
		Status:      apply_status.PENDING,
		Version:     1,
	})
	tx := &friendRollbackTx{fsStore: baseFS, aStore: aStore}
	uc := NewFriendshipUsecase(tx, nil, dupStore, aStore, nil, nil)

	if err := uc.PassFriendApply(ctx, "U_A", "U_B"); err != nil {
		t.Fatalf("PassFriendApply failed when first direction returned ErrDuplicateKey: %v", err)
	}
	if dupStore.calls != 2 {
		t.Fatalf("expected both directions to execute (2 calls), got %d", dupStore.calls)
	}
	if rel, ok := baseFS.relations["U_B:U_A"]; !ok || rel.Status != friendship_status.NORMAL {
		t.Fatalf("expected second direction U_B:U_A to be persisted as NORMAL, got %+v", rel)
	}
}
