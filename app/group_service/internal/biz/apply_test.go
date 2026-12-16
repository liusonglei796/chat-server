package biz

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"google.golang.org/grpc"

	grouppb "chat_server/api/gen/group"
	userpb "chat_server/api/gen/user"
	"chat_server/internal/infra/grpc_client"
	"chat_server/internal/infra/idempotency"
	"chat_server/pkg/enum/apply/apply_status"
	"chat_server/pkg/enum/group/add_mode"
	"chat_server/pkg/enum/group/group_status"
	"chat_server/pkg/event"
)

type fakeGroupApplyStore struct {
	mu      sync.Mutex
	applies map[string]*GroupApply
	byUuid  map[string]*GroupApply
}

func newFakeGroupApplyStore() *fakeGroupApplyStore {
	return &fakeGroupApplyStore{
		applies: make(map[string]*GroupApply),
		byUuid:  make(map[string]*GroupApply),
	}
}

func (f *fakeGroupApplyStore) putLocked(a *GroupApply) {
	cpy := *a
	key := cpy.ApplicantId + ":" + cpy.GroupId
	if old, ok := f.applies[key]; ok {
		delete(f.byUuid, old.Uuid)
	}
	f.applies[key] = &cpy
	f.byUuid[cpy.Uuid] = &cpy
}

func (f *fakeGroupApplyStore) seed(a *GroupApply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putLocked(a)
}

func (f *fakeGroupApplyStore) get(applicantId, groupId string) *GroupApply {
	f.mu.Lock()
	defer f.mu.Unlock()
	if a, ok := f.applies[applicantId+":"+groupId]; ok {
		cpy := *a
		return &cpy
	}
	return nil
}

func (f *fakeGroupApplyStore) FindByApplicantIdAndGroupId(_ context.Context, applicantId, groupId string) (*GroupApply, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if a, ok := f.applies[applicantId+":"+groupId]; ok {
		cpy := *a
		return &cpy, nil
	}
	return nil, kerrors.NotFound("DB_NOT_FOUND", "申请记录不存在")
}

func (f *fakeGroupApplyStore) FindByGroupIdPendingPaged(_ context.Context, groupId string, page, pageSize int) ([]GroupApply, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var pending []GroupApply
	for _, a := range f.applies {
		if a.GroupId == groupId && a.Status == apply_status.PENDING {
			pending = append(pending, *a)
		}
	}
	total := int64(len(pending))
	start := (page - 1) * pageSize
	if start >= len(pending) {
		return []GroupApply{}, total, nil
	}
	end := start + pageSize
	if end > len(pending) {
		end = len(pending)
	}
	return pending[start:end], total, nil
}

func (f *fakeGroupApplyStore) CreateApply(_ context.Context, apply *GroupApply) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := apply.ApplicantId + ":" + apply.GroupId
	if _, exists := f.applies[key]; exists {
		return ErrDuplicateKey
	}
	f.putLocked(apply)
	return nil
}

func (f *fakeGroupApplyStore) Update(_ context.Context, apply *GroupApply) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.putLocked(apply)
	return nil
}

func (f *fakeGroupApplyStore) UpdateWithVersion(_ context.Context, apply *GroupApply, expectedVersion int32) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := apply.ApplicantId + ":" + apply.GroupId
	cur, ok := f.applies[key]
	if !ok || cur.Version != expectedVersion {
		return false, nil
	}
	updated := *apply
	updated.Version = expectedVersion + 1
	f.putLocked(&updated)
	return true, nil
}

func (f *fakeGroupApplyStore) UpdateStatusIfPending(_ context.Context, uuid string, toStatus int8, expectedVersion int32) (bool, error) {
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

type rollbackTx struct {
	mu       sync.Mutex
	called   int
	gStore   *fakeGroupStore
	mStore   *fakeGroupMemberStore
	aStore   *fakeGroupApplyStore
	recorder *recordingEventRecorder
}

func (t *rollbackTx) InTx(ctx context.Context, fn func(ctx context.Context) error) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.called++

	gSnap := make(map[string]GroupInfo, len(t.gStore.groups))
	t.gStore.mu.Lock()
	for k, v := range t.gStore.groups {
		gSnap[k] = *v
	}
	t.gStore.mu.Unlock()

	mSnap := make(map[string]GroupMember, len(t.mStore.members))
	t.mStore.mu.Lock()
	for k, v := range t.mStore.members {
		mSnap[k] = *v
	}
	t.mStore.mu.Unlock()

	aSnap := make(map[string]GroupApply, len(t.aStore.applies))
	t.aStore.mu.Lock()
	for k, v := range t.aStore.applies {
		aSnap[k] = *v
	}
	t.aStore.mu.Unlock()

	var evLen int
	if t.recorder != nil {
		t.recorder.mu.Lock()
		evLen = len(t.recorder.events)
		t.recorder.mu.Unlock()
	}

	err := fn(ctx)
	if err != nil {
		t.gStore.mu.Lock()
		t.gStore.groups = make(map[string]*GroupInfo, len(gSnap))
		for k, v := range gSnap {
			cpy := v
			t.gStore.groups[k] = &cpy
		}
		t.gStore.mu.Unlock()

		t.mStore.mu.Lock()
		t.mStore.members = make(map[string]*GroupMember, len(mSnap))
		for k, v := range mSnap {
			cpy := v
			t.mStore.members[k] = &cpy
		}
		t.mStore.mu.Unlock()

		t.aStore.mu.Lock()
		t.aStore.applies = make(map[string]*GroupApply, len(aSnap))
		t.aStore.byUuid = make(map[string]*GroupApply, len(aSnap))
		for _, v := range aSnap {
			cpy := v
			t.aStore.putLocked(&cpy)
		}
		t.aStore.mu.Unlock()

		if t.recorder != nil {
			t.recorder.mu.Lock()
			t.recorder.events = t.recorder.events[:evLen]
			t.recorder.mu.Unlock()
		}
	}
	return err
}

type recordedOutboxEvent struct {
	aggregateId string
	eventType   string
	payload     []byte
}

type recordingEventRecorder struct {
	mu     sync.Mutex
	events []recordedOutboxEvent
}

func (r *recordingEventRecorder) Record(_ context.Context, aggregateId, eventType string, payload []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, recordedOutboxEvent{
		aggregateId: aggregateId,
		eventType:   eventType,
		payload:     append([]byte(nil), payload...),
	})
	return nil
}

type mockUserServiceClient struct {
	userpb.UserServiceClient
	users []*userpb.PublicUserInfo
}

func (m *mockUserServiceClient) BatchGetPublicUserInfo(_ context.Context, _ *userpb.BatchGetPublicUserInfoRequest, _ ...grpc.CallOption) (*userpb.BatchGetPublicUserInfoResponse, error) {
	return &userpb.BatchGetPublicUserInfoResponse{Users: m.users}, nil
}

func TestGroupUsecase_ApplyGroup_NonMember_AUDIT_And_ReapplyCAS(t *testing.T) {
	ctx := context.Background()

	gStore := &fakeGroupStore{
		groups: map[string]*GroupInfo{
			"G_AUDIT":   {Uuid: "G_AUDIT", Name: "审核群", AddMode: add_mode.AUDIT, Status: group_status.NORMAL, MemberCnt: 1},
			"G_DISABLE": {Uuid: "G_DISABLE", Name: "禁用群", AddMode: add_mode.AUDIT, Status: group_status.DISABLE, MemberCnt: 1},
			"G_DISMISS": {Uuid: "G_DISMISS", Name: "解散群", AddMode: add_mode.AUDIT, Status: group_status.DISMISS, MemberCnt: 0},
		},
	}
	mStore := &fakeGroupMemberStore{
		members: map[string]*GroupMember{
			"G_AUDIT:U_OWNER": {GroupUuid: "G_AUDIT", UserUuid: "U_OWNER", Role: 3},
		},
	}
	aStore := newFakeGroupApplyStore()
	idempStore := idempotency.NewMemoryStore()
	uc := NewGroupUsecase(nil, nil, gStore, mStore, aStore, idempStore)

	err := uc.ApplyGroup(ctx, "U_NEW", ApplyGroupRequest{
		GroupId:     "G_AUDIT",
		Message:     "第一次申请",
		ClientToken: "tok-1",
	})
	if err != nil {
		t.Fatalf("non-member ApplyGroup(AUDIT) failed: %v", err)
	}
	first := aStore.get("U_NEW", "G_AUDIT")
	if first == nil || first.Status != apply_status.PENDING || first.Version != 1 || first.Message != "第一次申请" {
		t.Fatalf("unexpected apply after first create: %+v", first)
	}
	if rec, ok := idempStore.Get("U_NEW", "ApplyGroup", "tok-1"); !ok || rec.Status != idempotency.StatusSuccess {
		t.Fatalf("expected persisted StatusSuccess idempotency record, got ok=%v rec=%+v", ok, rec)
	}

	err = uc.ApplyGroup(ctx, "U_NEW", ApplyGroupRequest{
		GroupId:     "G_AUDIT",
		Message:     "重复重放",
		ClientToken: "tok-1",
	})
	if err != nil {
		t.Fatalf("idempotent replay failed: %v", err)
	}
	if cur := aStore.get("U_NEW", "G_AUDIT"); cur.Version != 1 || cur.Message != "第一次申请" {
		t.Fatalf("expected replay to leave apply untouched, got %+v", cur)
	}

	idempStore.Seed(&idempotency.Record{
		UserID:         "U_NEW",
		Operation:      "ApplyGroup",
		IdempotencyKey: "tok-inflight",
		Status:         idempotency.StatusProcessing,
	})
	err = uc.ApplyGroup(ctx, "U_NEW", ApplyGroupRequest{
		GroupId:     "G_AUDIT",
		Message:     "处理中重试",
		ClientToken: "tok-inflight",
	})
	if err == nil || kerrors.Code(err) != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for in-progress ApplyGroup, got %v", err)
	}
	if cur := aStore.get("U_NEW", "G_AUDIT"); cur.Version != 1 || cur.Message != "第一次申请" {
		t.Fatalf("expected in-progress rejection to leave apply untouched, got %+v", cur)
	}

	if err := uc.RefuseGroupApply(ctx, "U_OWNER", "G_AUDIT", "U_NEW"); err != nil {
		t.Fatalf("RefuseGroupApply failed: %v", err)
	}
	afterRefuse := aStore.get("U_NEW", "G_AUDIT")
	if afterRefuse.Status != apply_status.REFUSE || afterRefuse.Version != 2 {
		t.Fatalf("expected REFUSE v2, got %+v", afterRefuse)
	}

	err = uc.ApplyGroup(ctx, "U_NEW", ApplyGroupRequest{
		GroupId: "G_AUDIT",
		Message: "再次申请",
	})
	if err != nil {
		t.Fatalf("re-apply after refuse failed: %v", err)
	}
	afterReapply := aStore.get("U_NEW", "G_AUDIT")
	if afterReapply.Status != apply_status.PENDING || afterReapply.Version != 3 || afterReapply.Message != "再次申请" {
		t.Fatalf("expected PENDING v3 with updated message, got %+v", afterReapply)
	}
	if afterReapply.Uuid == afterRefuse.Uuid {
		t.Fatalf("expected Uuid to rotate on re-apply, still %s", afterReapply.Uuid)
	}

	if err := uc.BlockGroupApply(ctx, "U_OWNER", "G_AUDIT", "U_NEW"); err != nil {
		t.Fatalf("BlockGroupApply failed: %v", err)
	}
	err = uc.ApplyGroup(ctx, "U_NEW", ApplyGroupRequest{GroupId: "G_AUDIT", Message: "黑名单重试"})
	if !grouppb.IsBlockedByUser(err) {
		t.Fatalf("expected BlockedByUser, got %v", err)
	}

	err = uc.ApplyGroup(ctx, "U_OWNER", ApplyGroupRequest{GroupId: "G_AUDIT"})
	if !grouppb.IsAlreadyInGroup(err) {
		t.Fatalf("expected AlreadyInGroup for owner, got %v", err)
	}

	if err := uc.ApplyGroup(ctx, "U_NEW2", ApplyGroupRequest{GroupId: "G_DISABLE"}); !grouppb.IsInvalidParam(err) {
		t.Fatalf("expected InvalidParam for disabled group, got %v", err)
	}
	if err := uc.ApplyGroup(ctx, "U_NEW2", ApplyGroupRequest{GroupId: "G_DISMISS"}); !grouppb.IsGroupNotFound(err) {
		t.Fatalf("expected GroupNotFound for dismissed group, got %v", err)
	}
	if err := uc.ApplyGroup(ctx, "U_NEW2", ApplyGroupRequest{GroupId: "G_MISSING"}); !grouppb.IsGroupNotFound(err) {
		t.Fatalf("expected GroupNotFound for missing group, got %v", err)
	}
}

func TestGroupUsecase_ApplyGroup_DIRECT_AtomicJoin_And_LimitRollback(t *testing.T) {
	ctx := context.Background()

	t.Run("direct join inserts apply + member + increments count + records group_joined", func(t *testing.T) {
		gStore := &fakeGroupStore{
			groups: map[string]*GroupInfo{
				"G_DIRECT": {
					Uuid:      "G_DIRECT",
					Name:      "直入群",
					Avatar:    "https://example.com/direct.png",
					AddMode:   add_mode.DIRECT,
					Status:    group_status.NORMAL,
					MemberCnt: 1,
				},
			},
		}
		mStore := &fakeGroupMemberStore{members: make(map[string]*GroupMember)}
		aStore := newFakeGroupApplyStore()
		rec := &recordingEventRecorder{}
		tx := &rollbackTx{gStore: gStore, mStore: mStore, aStore: aStore, recorder: rec}
		uc := NewGroupUsecase(tx, rec, gStore, mStore, aStore, nil)

		if err := uc.ApplyGroup(ctx, "U_JOINER", ApplyGroupRequest{GroupId: "G_DIRECT", Message: "hi"}); err != nil {
			t.Fatalf("ApplyGroup(DIRECT) failed: %v", err)
		}

		if tx.called != 1 {
			t.Fatalf("expected single local tx, got %d", tx.called)
		}
		app := aStore.get("U_JOINER", "G_DIRECT")
		if app == nil || app.Status != apply_status.AGREE {
			t.Fatalf("expected apply status AGREE, got %+v", app)
		}
		if _, ok := mStore.members["G_DIRECT:U_JOINER"]; !ok {
			t.Fatal("expected U_JOINER added to group_member")
		}
		if gStore.groups["G_DIRECT"].MemberCnt != 2 {
			t.Fatalf("expected MemberCnt=2, got %d", gStore.groups["G_DIRECT"].MemberCnt)
		}
		if len(rec.events) != 1 || rec.events[0].eventType != event.EventGroupJoined {
			t.Fatalf("expected 1 EventGroupJoined outbox event, got %+v", rec.events)
		}
		var joined event.GroupJoinedEvent
		if err := json.Unmarshal(rec.events[0].payload, &joined); err != nil {
			t.Fatalf("unmarshal EventGroupJoined failed: %v", err)
		}
		if joined.GroupId != "G_DIRECT" || joined.UserId != "U_JOINER" || joined.GroupName != "直入群" || joined.GroupAvatar != "https://example.com/direct.png" {
			t.Fatalf("unexpected EventGroupJoined payload: %+v", joined)
		}
	})

	t.Run("direct join rolls back completely when group hits 500 member limit", func(t *testing.T) {
		gStore := &fakeGroupStore{
			groups: map[string]*GroupInfo{
				"G_FULL": {
					Uuid:      "G_FULL",
					Name:      "满员直入群",
					AddMode:   add_mode.DIRECT,
					Status:    group_status.NORMAL,
					MemberCnt: 500,
				},
			},
		}
		mStore := &fakeGroupMemberStore{members: make(map[string]*GroupMember)}
		aStore := newFakeGroupApplyStore()
		rec := &recordingEventRecorder{}
		tx := &rollbackTx{gStore: gStore, mStore: mStore, aStore: aStore, recorder: rec}
		uc := NewGroupUsecase(tx, rec, gStore, mStore, aStore, nil)

		err := uc.ApplyGroup(ctx, "U_OVERFLOW", ApplyGroupRequest{GroupId: "G_FULL"})
		if !grouppb.IsGroupLimitExceeded(err) {
			t.Fatalf("expected GroupLimitExceeded, got %v", err)
		}
		if app := aStore.get("U_OVERFLOW", "G_FULL"); app != nil {
			t.Fatalf("expected group_apply rolled back, still got %+v", app)
		}
		if _, ok := mStore.members["G_FULL:U_OVERFLOW"]; ok {
			t.Fatal("expected group_member rolled back")
		}
		if len(rec.events) != 0 {
			t.Fatalf("expected 0 outbox events after rollback, got %d", len(rec.events))
		}
	})
}

func TestGroupUsecase_PassGroupApply_AtomicJoin_LimitRollback_And_Concurrent(t *testing.T) {
	ctx := context.Background()

	t.Run("permission and not-found checks", func(t *testing.T) {
		gStore := &fakeGroupStore{
			groups: map[string]*GroupInfo{
				"G1": {Uuid: "G1", Name: "群1", Status: group_status.NORMAL, MemberCnt: 2},
			},
		}
		mStore := &fakeGroupMemberStore{
			members: map[string]*GroupMember{
				"G1:U_ADMIN":  {GroupUuid: "G1", UserUuid: "U_ADMIN", Role: 2},
				"G1:U_NORMAL": {GroupUuid: "G1", UserUuid: "U_NORMAL", Role: 1},
			},
		}
		aStore := newFakeGroupApplyStore()
		uc := NewGroupUsecase(nil, nil, gStore, mStore, aStore, nil)

		if err := uc.PassGroupApply(ctx, "U_OUTSIDER", "G1", "U_APP"); !grouppb.IsForbidden(err) {
			t.Fatalf("expected Forbidden for non-member, got %v", err)
		}
		if err := uc.PassGroupApply(ctx, "U_NORMAL", "G1", "U_APP"); !grouppb.IsNoPermission(err) {
			t.Fatalf("expected NoPermission for normal member, got %v", err)
		}
		if err := uc.PassGroupApply(ctx, "U_ADMIN", "G1", "U_MISSING"); !grouppb.IsApplyNotFound(err) {
			t.Fatalf("expected ApplyNotFound for missing apply, got %v", err)
		}
	})

	t.Run("happy path atomically approves, joins, increments, emits group_joined", func(t *testing.T) {
		gStore := &fakeGroupStore{
			groups: map[string]*GroupInfo{
				"G1": {Uuid: "G1", Name: "测试群", Avatar: "a.png", Status: group_status.NORMAL, MemberCnt: 1},
			},
		}
		mStore := &fakeGroupMemberStore{
			members: map[string]*GroupMember{
				"G1:U_ADMIN": {GroupUuid: "G1", UserUuid: "U_ADMIN", Role: 2},
			},
		}
		aStore := newFakeGroupApplyStore()
		aStore.seed(&GroupApply{
			Uuid:        "A_PASS_1",
			ApplicantId: "U_APP",
			GroupId:     "G1",
			Status:      apply_status.PENDING,
			Version:     1,
		})
		rec := &recordingEventRecorder{}
		tx := &rollbackTx{gStore: gStore, mStore: mStore, aStore: aStore, recorder: rec}
		uc := NewGroupUsecase(tx, rec, gStore, mStore, aStore, nil)

		if err := uc.PassGroupApply(ctx, "U_ADMIN", "G1", "U_APP"); err != nil {
			t.Fatalf("PassGroupApply failed: %v", err)
		}
		if tx.called != 1 {
			t.Fatalf("expected 1 local tx, got %d", tx.called)
		}
		app := aStore.get("U_APP", "G1")
		if app.Status != apply_status.AGREE || app.Version != 2 {
			t.Fatalf("expected AGREE v2, got %+v", app)
		}
		if _, ok := mStore.members["G1:U_APP"]; !ok {
			t.Fatal("expected U_APP joined group_member")
		}
		if gStore.groups["G1"].MemberCnt != 2 {
			t.Fatalf("expected MemberCnt=2, got %d", gStore.groups["G1"].MemberCnt)
		}
		if len(rec.events) != 1 || rec.events[0].eventType != event.EventGroupJoined {
			t.Fatalf("expected 1 EventGroupJoined, got %+v", rec.events)
		}

		if err := uc.PassGroupApply(ctx, "U_ADMIN", "G1", "U_APP"); err != nil {
			t.Fatalf("repeat PassGroupApply should be idempotent, got %v", err)
		}
		if tx.called != 1 || len(rec.events) != 1 {
			t.Fatalf("repeat PassGroupApply should not re-enter tx or emit events: tx=%d events=%d", tx.called, len(rec.events))
		}
	})

	t.Run("500-member limit rolls back apply status approval too", func(t *testing.T) {
		gStore := &fakeGroupStore{
			groups: map[string]*GroupInfo{
				"G_FULL": {Uuid: "G_FULL", Name: "满人群", Status: group_status.NORMAL, MemberCnt: 500},
			},
		}
		mStore := &fakeGroupMemberStore{
			members: map[string]*GroupMember{
				"G_FULL:U_ADMIN": {GroupUuid: "G_FULL", UserUuid: "U_ADMIN", Role: 2},
			},
		}
		aStore := newFakeGroupApplyStore()
		aStore.seed(&GroupApply{
			Uuid:        "A_FULL_1",
			ApplicantId: "U_APP",
			GroupId:     "G_FULL",
			Status:      apply_status.PENDING,
			Version:     1,
		})
		rec := &recordingEventRecorder{}
		tx := &rollbackTx{gStore: gStore, mStore: mStore, aStore: aStore, recorder: rec}
		uc := NewGroupUsecase(tx, rec, gStore, mStore, aStore, nil)

		err := uc.PassGroupApply(ctx, "U_ADMIN", "G_FULL", "U_APP")
		if !grouppb.IsGroupLimitExceeded(err) {
			t.Fatalf("expected GroupLimitExceeded, got %v", err)
		}
		app := aStore.get("U_APP", "G_FULL")
		if app.Status != apply_status.PENDING || app.Version != 1 {
			t.Fatalf("expected apply rolled back to PENDING v1, got %+v", app)
		}
		if _, ok := mStore.members["G_FULL:U_APP"]; ok {
			t.Fatal("expected group_member rolled back")
		}
		if len(rec.events) != 0 {
			t.Fatalf("expected 0 outbox events, got %d", len(rec.events))
		}
	})

	t.Run("concurrent approvals by two admins succeed idempotently with single join & single event", func(t *testing.T) {
		gStore := &fakeGroupStore{
			groups: map[string]*GroupInfo{
				"G_CONC": {Uuid: "G_CONC", Name: "并发群", Status: group_status.NORMAL, MemberCnt: 2},
			},
		}
		mStore := &fakeGroupMemberStore{
			members: map[string]*GroupMember{
				"G_CONC:U_ADMIN1": {GroupUuid: "G_CONC", UserUuid: "U_ADMIN1", Role: 2},
				"G_CONC:U_ADMIN2": {GroupUuid: "G_CONC", UserUuid: "U_ADMIN2", Role: 3},
			},
		}
		aStore := newFakeGroupApplyStore()
		aStore.seed(&GroupApply{
			Uuid:        "A_CONC_1",
			ApplicantId: "U_APP",
			GroupId:     "G_CONC",
			Status:      apply_status.PENDING,
			Version:     1,
		})
		rec := &recordingEventRecorder{}
		tx := &rollbackTx{gStore: gStore, mStore: mStore, aStore: aStore, recorder: rec}
		uc := NewGroupUsecase(tx, rec, gStore, mStore, aStore, nil)

		var wg sync.WaitGroup
		errs := make([]error, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			errs[0] = uc.PassGroupApply(ctx, "U_ADMIN1", "G_CONC", "U_APP")
		}()
		go func() {
			defer wg.Done()
			errs[1] = uc.PassGroupApply(ctx, "U_ADMIN2", "G_CONC", "U_APP")
		}()
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Fatalf("goroutine %d failed: %v", i, err)
			}
		}
		if gStore.groups["G_CONC"].MemberCnt != 3 {
			t.Fatalf("expected MemberCnt=3 (incremented once), got %d", gStore.groups["G_CONC"].MemberCnt)
		}
		if len(rec.events) != 1 {
			t.Fatalf("expected exactly 1 EventGroupJoined, got %d", len(rec.events))
		}
	})
}

func TestGroupUsecase_RefuseAndBlockGroupApply_StateMachine(t *testing.T) {
	ctx := context.Background()

	setup := func(initialStatus int8) (*GroupUsecase, *fakeGroupApplyStore) {
		mStore := &fakeGroupMemberStore{
			members: map[string]*GroupMember{
				"G1:U_ADMIN":  {GroupUuid: "G1", UserUuid: "U_ADMIN", Role: 2},
				"G1:U_NORMAL": {GroupUuid: "G1", UserUuid: "U_NORMAL", Role: 1},
			},
		}
		aStore := newFakeGroupApplyStore()
		aStore.seed(&GroupApply{
			Uuid:        "A_SM_1",
			ApplicantId: "U_APP",
			GroupId:     "G1",
			Status:      initialStatus,
			Version:     1,
		})
		uc := NewGroupUsecase(nil, nil, &fakeGroupStore{}, mStore, aStore, nil)
		return uc, aStore
	}

	t.Run("refuse pending -> idempotent retry -> block fails", func(t *testing.T) {
		uc, aStore := setup(apply_status.PENDING)
		if err := uc.RefuseGroupApply(ctx, "U_ADMIN", "G1", "U_APP"); err != nil {
			t.Fatalf("RefuseGroupApply failed: %v", err)
		}
		if aStore.get("U_APP", "G1").Status != apply_status.REFUSE {
			t.Fatalf("expected REFUSE status")
		}
		if err := uc.RefuseGroupApply(ctx, "U_ADMIN", "G1", "U_APP"); err != nil {
			t.Fatalf("repeat RefuseGroupApply should heal idempotently, got %v", err)
		}
		if err := uc.BlockGroupApply(ctx, "U_ADMIN", "G1", "U_APP"); !grouppb.IsApplyAlreadyProcessed(err) {
			t.Fatalf("expected ApplyAlreadyProcessed when blocking refused apply, got %v", err)
		}
	})

	t.Run("block pending -> idempotent retry -> refuse fails", func(t *testing.T) {
		uc, aStore := setup(apply_status.PENDING)
		if err := uc.BlockGroupApply(ctx, "U_ADMIN", "G1", "U_APP"); err != nil {
			t.Fatalf("BlockGroupApply failed: %v", err)
		}
		if aStore.get("U_APP", "G1").Status != apply_status.BLOCKED {
			t.Fatalf("expected BLOCKED status")
		}
		if err := uc.BlockGroupApply(ctx, "U_ADMIN", "G1", "U_APP"); err != nil {
			t.Fatalf("repeat BlockGroupApply should heal idempotently, got %v", err)
		}
		if err := uc.RefuseGroupApply(ctx, "U_ADMIN", "G1", "U_APP"); !grouppb.IsApplyAlreadyProcessed(err) {
			t.Fatalf("expected ApplyAlreadyProcessed when refusing blocked apply, got %v", err)
		}
	})

	t.Run("not found and permission errors", func(t *testing.T) {
		uc, _ := setup(apply_status.PENDING)
		if err := uc.RefuseGroupApply(ctx, "U_ADMIN", "G1", "U_NONE"); !grouppb.IsApplyNotFound(err) {
			t.Fatalf("expected ApplyNotFound on refuse, got %v", err)
		}
		if err := uc.BlockGroupApply(ctx, "U_ADMIN", "G1", "U_NONE"); !grouppb.IsApplyNotFound(err) {
			t.Fatalf("expected ApplyNotFound on block, got %v", err)
		}
		if err := uc.RefuseGroupApply(ctx, "U_NORMAL", "G1", "U_APP"); !grouppb.IsNoPermission(err) {
			t.Fatalf("expected NoPermission on refuse, got %v", err)
		}
		if err := uc.BlockGroupApply(ctx, "U_OUTSIDER", "G1", "U_APP"); !grouppb.IsForbidden(err) {
			t.Fatalf("expected Forbidden on block, got %v", err)
		}
	})
}

func TestGroupUsecase_GetGroupApplyList(t *testing.T) {
	ctx := context.Background()
	oldUserClient := grpc_client.UserClient
	grpc_client.UserClient = &mockUserServiceClient{
		users: []*userpb.PublicUserInfo{
			{Uuid: "U_1", Nickname: "Alice", Avatar: "a1.png"},
			{Uuid: "U_2", Nickname: "Bob", Avatar: "a2.png"},
		},
	}
	defer func() {
		grpc_client.UserClient = oldUserClient
	}()

	mStore := &fakeGroupMemberStore{
		members: map[string]*GroupMember{
			"G1:U_ADMIN":  {GroupUuid: "G1", UserUuid: "U_ADMIN", Role: 2},
			"G1:U_NORMAL": {GroupUuid: "G1", UserUuid: "U_NORMAL", Role: 1},
		},
	}
	aStore := newFakeGroupApplyStore()
	aStore.seed(&GroupApply{Uuid: "A1", ApplicantId: "U_1", GroupId: "G1", Status: apply_status.PENDING, Message: "请通过", Version: 1})
	aStore.seed(&GroupApply{Uuid: "A2", ApplicantId: "U_2", GroupId: "G1", Status: apply_status.PENDING, Message: "", Version: 1})
	aStore.seed(&GroupApply{Uuid: "A3", ApplicantId: "U_3", GroupId: "G1", Status: apply_status.REFUSE, Message: "ignored", Version: 2})

	uc := NewGroupUsecase(nil, nil, &fakeGroupStore{}, mStore, aStore, nil)

	if _, err := uc.GetGroupApplyList(ctx, "U_OUTSIDER", "G1", 1, 20); !grouppb.IsForbidden(err) {
		t.Fatalf("expected Forbidden for non-member, got %v", err)
	}
	if _, err := uc.GetGroupApplyList(ctx, "U_NORMAL", "G1", 1, 20); !grouppb.IsForbidden(err) {
		t.Fatalf("expected Forbidden for normal member, got %v", err)
	}

	rsp, err := uc.GetGroupApplyList(ctx, "U_ADMIN", "G1", 0, 0)
	if err != nil {
		t.Fatalf("GetGroupApplyList failed: %v", err)
	}
	if rsp.Total != 2 || len(rsp.List) != 2 {
		t.Fatalf("expected 2 pending applies, got total=%d len=%d", rsp.Total, len(rsp.List))
	}
	msgs := make(map[string]string, 2)
	for _, item := range rsp.List {
		msgs[item.ApplicantId] = item.Message
	}
	if msgs["U_1"] != "请通过" || msgs["U_2"] != "" {
		t.Fatalf("unexpected raw messages: %+v", msgs)
	}
}

type casFallbackErrGroupApplyStore struct {
	*fakeGroupApplyStore
	findCalls int
	secondErr error
}

func (s *casFallbackErrGroupApplyStore) FindByApplicantIdAndGroupId(ctx context.Context, applicantId, groupId string) (*GroupApply, error) {
	s.findCalls++
	if s.findCalls >= 2 && s.secondErr != nil {
		return nil, s.secondErr
	}
	return s.fakeGroupApplyStore.FindByApplicantIdAndGroupId(ctx, applicantId, groupId)
}

func (s *casFallbackErrGroupApplyStore) UpdateStatusIfPending(_ context.Context, _ string, _ int8, _ int32) (bool, error) {
	return false, nil
}

func TestGroupUsecase_CASFallbackTransientDBErrorReturnsServerBusy(t *testing.T) {
	ctx := context.Background()
	mStore := &fakeGroupMemberStore{
		members: map[string]*GroupMember{
			"G1:U_ADMIN": {GroupUuid: "G1", UserUuid: "U_ADMIN", Role: 2},
		},
	}
	base := newFakeGroupApplyStore()
	base.seed(&GroupApply{
		Uuid:        "A_TRANSIENT",
		ApplicantId: "U_APP",
		GroupId:     "G1",
		Status:      apply_status.PENDING,
		Version:     1,
	})
	store := &casFallbackErrGroupApplyStore{
		fakeGroupApplyStore: base,
		secondErr:           errors.New("mysql connection reset"),
	}
	uc := NewGroupUsecase(nil, nil, &fakeGroupStore{}, mStore, store, nil)

	err := uc.RefuseGroupApply(ctx, "U_ADMIN", "G1", "U_APP")
	if !grouppb.IsServerBusy(err) {
		t.Fatalf("expected 503 ServerBusy on transient DB error during CAS fallback, got: %v", err)
	}
	if grouppb.IsApplyNotFound(err) {
		t.Fatalf("transient DB error must not be masked as ApplyNotFound: %v", err)
	}
}
