package biz

import (
	"context"
	"database/sql"
	"net/http"
	"sync"
	"testing"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"

	grouppb "chat_server/api/gen/group"
	"chat_server/internal/infra/idempotency"
	"chat_server/pkg/enum/group/add_mode"
	"chat_server/pkg/enum/group/group_status"
)

type fakeGroupStore struct {
	GroupStore
	mu        sync.Mutex
	groups    map[string]*GroupInfo
	findCalls map[string]int
}

func (f *fakeGroupStore) FindByUuid(_ context.Context, uuid string) (*GroupInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.findCalls == nil {
		f.findCalls = make(map[string]int)
	}
	f.findCalls[uuid]++
	if g, ok := f.groups[uuid]; ok {
		cpy := *g
		return &cpy, nil
	}
	return nil, grouppb.ErrorGroupNotFound("群组不存在")
}

func (f *fakeGroupStore) findCount(uuid string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.findCalls[uuid]
}

func (f *fakeGroupStore) FindByOwnerIdAndName(_ context.Context, ownerId, name string) (*GroupInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, g := range f.groups {
		if g.OwnerId == ownerId && g.Name == name && g.Status == 0 {
			cpy := *g
			return &cpy, nil
		}
	}
	return nil, grouppb.ErrorGroupNotFound("群组不存在")
}

func (f *fakeGroupStore) CreateGroup(_ context.Context, group *GroupInfo) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.groups == nil {
		f.groups = make(map[string]*GroupInfo)
	}
	f.groups[group.Uuid] = group
	return nil
}

func (f *fakeGroupStore) Update(_ context.Context, group *GroupInfo) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groups[group.Uuid] = group
	return nil
}

func (f *fakeGroupStore) UpdateWithVersion(_ context.Context, uuid string, expectedVersion int32, updates map[string]interface{}) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	current, ok := f.groups[uuid]
	if !ok {
		return grouppb.ErrorGroupNotFound("群组不存在")
	}
	if current.Version != expectedVersion {
		return grouppb.ErrorGroupConflict("群资料已被他人修改，请刷新后重试")
	}
	for k, v := range updates {
		switch k {
		case "name":
			current.Name = v.(string)
		case "avatar":
			current.Avatar = v.(string)
		case "notice":
			current.Notice = v.(string)
		case "add_mode":
			current.AddMode = v.(int8)
		}
	}
	current.Version = expectedVersion + 1
	return nil
}

func (f *fakeGroupStore) DismissGroupWithCAS(_ context.Context, uuid, ownerId string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	current, ok := f.groups[uuid]
	if !ok || current.OwnerId != ownerId || current.Status == group_status.DISMISS {
		return false, nil
	}
	current.Status = group_status.DISMISS
	current.Version++
	return true, nil
}

func (f *fakeGroupStore) IncrementMemberCountWithLimit(_ context.Context, uuid string, maxLimit int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	current, ok := f.groups[uuid]
	if !ok || current.MemberCnt >= maxLimit {
		return false, nil
	}
	current.MemberCnt++
	return true, nil
}

func (f *fakeGroupStore) DecrementMemberCountBy(_ context.Context, uuid string, count int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if current, ok := f.groups[uuid]; ok {
		current.MemberCnt -= count
		if current.MemberCnt < 0 {
			current.MemberCnt = 0
		}
	}
	return nil
}

type fakeGroupMemberStore struct {
	GroupMemberStore
	mu      sync.Mutex
	members map[string]*GroupMember
}

func (f *fakeGroupMemberStore) FindByGroupAndUser(_ context.Context, groupUuid, userUuid string) (*GroupMember, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := groupUuid + ":" + userUuid
	if m, ok := f.members[key]; ok {
		return m, nil
	}
	return nil, grouppb.ErrorMemberNotFound("成员不存在")
}

func (f *fakeGroupMemberStore) FindByGroupUuid(_ context.Context, groupUuid string) ([]GroupMember, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var result []GroupMember
	for _, m := range f.members {
		if m.GroupUuid == groupUuid {
			result = append(result, *m)
		}
	}
	return result, nil
}

func (f *fakeGroupMemberStore) CreateGroupMember(_ context.Context, member *GroupMember) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.members == nil {
		f.members = make(map[string]*GroupMember)
	}
	f.members[member.GroupUuid+":"+member.UserUuid] = member
	return nil
}

func (f *fakeGroupMemberStore) CreateGroupMemberOrIgnore(_ context.Context, member *GroupMember) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.members == nil {
		f.members = make(map[string]*GroupMember)
	}
	key := member.GroupUuid + ":" + member.UserUuid
	if _, ok := f.members[key]; ok {
		return false, nil
	}
	f.members[key] = member
	return true, nil
}

func (f *fakeGroupMemberStore) DeleteMemberIfNotOwner(_ context.Context, groupUuid, userUuid string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := groupUuid + ":" + userUuid
	m, ok := f.members[key]
	if !ok || m.Role == 3 {
		return false, nil
	}
	delete(f.members, key)
	return true, nil
}

func (f *fakeGroupMemberStore) DeleteByGroupUuid(_ context.Context, groupUuid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, m := range f.members {
		if m.GroupUuid == groupUuid {
			delete(f.members, k)
		}
	}
	return nil
}

func (f *fakeGroupMemberStore) DeleteByUserUuids(_ context.Context, groupUuid string, userUuids []string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var deleted int64
	for _, uid := range userUuids {
		key := groupUuid + ":" + uid
		if _, ok := f.members[key]; ok {
			delete(f.members, key)
			deleted++
		}
	}
	return deleted, nil
}

func (f *fakeGroupMemberStore) UpdateMuteUntil(_ context.Context, groupUuid, userUuid string, muteUntil *time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := groupUuid + ":" + userUuid
	m, ok := f.members[key]
	if !ok {
		return grouppb.ErrorMemberNotFound("成员不存在")
	}
	if muteUntil != nil {
		m.MuteUntil = sql.NullTime{Time: *muteUntil, Valid: true}
	} else {
		m.MuteUntil = sql.NullTime{}
	}
	return nil
}

func TestGroupService_UpdateGroupInfo_OptimisticLock(t *testing.T) {
	ctx := context.Background()

	setupUsecase := func() (*GroupUsecase, *fakeGroupStore) {
		gStore := &fakeGroupStore{
			groups: map[string]*GroupInfo{
				"G1001": {
					Uuid:    "G1001",
					Name:    "原群名",
					Version: 1,
				},
			},
		}
		mStore := &fakeGroupMemberStore{
			members: map[string]*GroupMember{
				"G1001:U_ADMIN": {
					GroupUuid: "G1001",
					UserUuid:  "U_ADMIN",
					Role:      2,
				},
			},
		}
		uc := NewGroupUsecase(nil, nil, gStore, mStore, nil, nil)
		return uc, gStore
	}

	t.Run("success with matching version", func(t *testing.T) {
		uc, gStore := setupUsecase()
		newName := "新群名"
		version := int32(1)
		req := UpdateGroupInfoRequest{
			Uuid:    "G1001",
			Name:    &newName,
			Version: &version,
		}

		err := uc.UpdateGroupInfo(ctx, "U_ADMIN", req)
		if err != nil {
			t.Fatalf("expected nil err, got: %v", err)
		}

		updated := gStore.groups["G1001"]
		if updated.Name != "新群名" {
			t.Errorf("expected name '新群名', got '%s'", updated.Name)
		}
		if updated.Version != 2 {
			t.Errorf("expected version 2, got %d", updated.Version)
		}
	})

	t.Run("conflict with mismatched version", func(t *testing.T) {
		uc, _ := setupUsecase()
		newName := "新群名"
		staleVersion := int32(0)
		req := UpdateGroupInfoRequest{
			Uuid:    "G1001",
			Name:    &newName,
			Version: &staleVersion,
		}

		err := uc.UpdateGroupInfo(ctx, "U_ADMIN", req)
		if err == nil {
			t.Fatal("expected conflict error, got nil")
		}

		if !grouppb.IsGroupConflict(err) {
			t.Errorf("expected GroupConflict, got err: %v", err)
		}
	})

	t.Run("conflict version but identical content heals idempotently", func(t *testing.T) {
		uc, gStore := setupUsecase()
		existingName := gStore.groups["G1001"].Name
		staleVersion := int32(0)
		req := UpdateGroupInfoRequest{
			Uuid:    "G1001",
			Name:    &existingName,
			Version: &staleVersion,
		}

		err := uc.UpdateGroupInfo(ctx, "U_ADMIN", req)
		if err != nil {
			t.Fatalf("expected nil err for identical content retry, got: %v", err)
		}
	})

	t.Run("error when version is missing", func(t *testing.T) {
		uc, _ := setupUsecase()
		newName := "新群名"
		req := UpdateGroupInfoRequest{
			Uuid:    "G1001",
			Name:    &newName,
			Version: nil,
		}

		err := uc.UpdateGroupInfo(ctx, "U_ADMIN", req)
		if err == nil {
			t.Fatal("expected error for missing version, got nil")
		}
		if !grouppb.IsInvalidParam(err) {
			t.Errorf("expected InvalidParam, got: %v", err)
		}
	})

	t.Run("only non-nil fields updated", func(t *testing.T) {
		uc, gStore := setupUsecase()
		gStore.groups["G1001"].Notice = "初始公告"
		newName := "仅修改群名"
		version := int32(1)
		req := UpdateGroupInfoRequest{
			Uuid:    "G1001",
			Name:    &newName,
			Notice:  nil,
			Version: &version,
		}

		err := uc.UpdateGroupInfo(ctx, "U_ADMIN", req)
		if err != nil {
			t.Fatalf("expected nil err, got: %v", err)
		}

		updated := gStore.groups["G1001"]
		if updated.Name != "仅修改群名" {
			t.Errorf("expected name '仅修改群名', got '%s'", updated.Name)
		}
		if updated.Notice != "初始公告" {
			t.Errorf("expected notice '初始公告' to remain untouched, got '%s'", updated.Notice)
		}
		if updated.Version != 2 {
			t.Errorf("expected version 2, got %d", updated.Version)
		}
	})
}

func TestGroupService_CreateGroup_Idempotent(t *testing.T) {
	ctx := context.Background()

	gStore := &fakeGroupStore{groups: make(map[string]*GroupInfo)}
	mStore := &fakeGroupMemberStore{members: make(map[string]*GroupMember)}
	idempStore := idempotency.NewMemoryStore()
	uc := NewGroupUsecase(nil, nil, gStore, mStore, nil, idempStore)

	req := CreateGroupRequest{
		Name:        "幂等架构群",
		Notice:      "测试群公告",
		AddMode:     1,
		ClientToken: "client-token-9999",
	}

	gid1, err1 := uc.CreateGroup(ctx, "U1001", req)
	if err1 != nil {
		t.Fatalf("first CreateGroup failed: %v", err1)
	}
	if gid1 == "" {
		t.Fatal("expected non-empty group id")
	}
	if len(gStore.groups) != 1 {
		t.Fatalf("expected 1 group in store, got %d", len(gStore.groups))
	}
	rec, ok := idempStore.Get("U1001", "CreateGroup", "client-token-9999")
	if !ok || rec.Status != idempotency.StatusSuccess {
		t.Fatalf("expected persisted StatusSuccess idempotency record, got ok=%v rec=%+v", ok, rec)
	}

	gid2, err2 := uc.CreateGroup(ctx, "U1001", req)
	if err2 != nil {
		t.Fatalf("replay CreateGroup failed: %v", err2)
	}
	if gid2 != gid1 {
		t.Fatalf("expected replayed group id %s, got %s", gid1, gid2)
	}
	if len(gStore.groups) != 1 {
		t.Fatalf("expected still exactly 1 group in store, got %d", len(gStore.groups))
	}

	reqNoToken := CreateGroupRequest{
		Name:    "幂等架构群",
		Notice:  "不同公告",
		AddMode: 1,
	}
	_, err3 := uc.CreateGroup(ctx, "U1001", reqNoToken)
	if err3 == nil {
		t.Fatal("expected duplicate name error, got nil")
	}
	if !grouppb.IsInvalidParam(err3) {
		t.Errorf("expected InvalidParam, got %v", err3)
	}

	idempStore.Seed(&idempotency.Record{
		UserID:         "U1001",
		Operation:      "CreateGroup",
		IdempotencyKey: "client-token-inflight",
		Status:         idempotency.StatusProcessing,
	})
	_, errInflight := uc.CreateGroup(ctx, "U1001", CreateGroupRequest{
		Name:        "并发处理中群",
		AddMode:     1,
		ClientToken: "client-token-inflight",
	})
	if errInflight == nil || kerrors.Code(errInflight) != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for in-progress request, got %v", errInflight)
	}
	if len(gStore.groups) != 1 {
		t.Fatalf("expected still 1 group after in-progress rejection, got %d", len(gStore.groups))
	}

	idempStore.Seed(&idempotency.Record{
		UserID:         "U1001",
		Operation:      "CreateGroup",
		IdempotencyKey: "client-token-corrupt",
		Status:         idempotency.StatusSuccess,
		Response:       []byte("{corrupt"),
	})
	_, errCorrupt := uc.CreateGroup(ctx, "U1001", CreateGroupRequest{
		Name:        "损坏回放群",
		AddMode:     1,
		ClientToken: "client-token-corrupt",
	})
	if errCorrupt == nil {
		t.Fatal("expected error for corrupt idempotency replay payload, got nil")
	}
	if len(gStore.groups) != 1 {
		t.Fatalf("expected corrupt replay not to fall through and create a group, got %d groups", len(gStore.groups))
	}
}

func TestGroupService_AddGroupMember_CapacityLimit(t *testing.T) {
	ctx := context.Background()
	gStore := &fakeGroupStore{
		groups: map[string]*GroupInfo{
			"G1001": {
				Uuid:      "G1001",
				Name:      "满人群",
				MemberCnt: 499,
				OwnerId:   "U_OWNER",
				Status:    0,
			},
		},
	}
	mStore := &fakeGroupMemberStore{members: make(map[string]*GroupMember)}
	uc := NewGroupUsecase(nil, nil, gStore, mStore, nil, nil)

	var wg sync.WaitGroup
	errs := make([]error, 2)

	wg.Add(2)
	go func() {
		defer wg.Done()
		errs[0] = uc.AddGroupMember(ctx, "G1001", "USER_1", 1)
	}()
	go func() {
		defer wg.Done()
		errs[1] = uc.AddGroupMember(ctx, "G1001", "USER_2", 1)
	}()
	wg.Wait()

	var successCount, limitCount int
	for _, err := range errs {
		if err == nil {
			successCount++
		} else if grouppb.IsGroupLimitExceeded(err) {
			limitCount++
		} else {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	if successCount != 1 || limitCount != 1 {
		t.Fatalf("expected 1 success and 1 limit exceeded, got %d successes and %d limit errors", successCount, limitCount)
	}

	if gStore.groups["G1001"].MemberCnt != 500 {
		t.Fatalf("expected MemberCnt to be 500, got %d", gStore.groups["G1001"].MemberCnt)
	}
}

func TestGroupService_AddGroupMember_Idempotent(t *testing.T) {
	ctx := context.Background()
	gStore := &fakeGroupStore{
		groups: map[string]*GroupInfo{
			"G1001": {
				Uuid:      "G1001",
				Name:      "测试群",
				MemberCnt: 1,
				OwnerId:   "U_OWNER",
				Status:    0,
			},
		},
	}
	mStore := &fakeGroupMemberStore{members: make(map[string]*GroupMember)}
	uc := NewGroupUsecase(nil, nil, gStore, mStore, nil, nil)

	err1 := uc.AddGroupMember(ctx, "G1001", "USER_1", 1)
	if err1 != nil {
		t.Fatalf("first AddGroupMember failed: %v", err1)
	}
	if gStore.groups["G1001"].MemberCnt != 2 {
		t.Fatalf("expected MemberCnt 2, got %d", gStore.groups["G1001"].MemberCnt)
	}

	err2 := uc.AddGroupMember(ctx, "G1001", "USER_1", 1)
	if err2 != nil {
		t.Fatalf("idempotent AddGroupMember failed: %v", err2)
	}
	if gStore.groups["G1001"].MemberCnt != 2 {
		t.Fatalf("expected MemberCnt still 2 after duplicate add, got %d", gStore.groups["G1001"].MemberCnt)
	}
}

func TestGroupUsecase_LoadGroupInfo_DirectDBAndDisabledRejection(t *testing.T) {
	ctx := context.Background()

	gStore := &fakeGroupStore{
		groups: map[string]*GroupInfo{
			"G_DIS": {Uuid: "G_DIS", Name: "禁用群", AddMode: add_mode.AUDIT, Status: group_status.DISABLE, MemberCnt: 2},
		},
	}
	mStore := &fakeGroupMemberStore{
		members: map[string]*GroupMember{
			"G_DIS:U_MEM": {GroupUuid: "G_DIS", UserUuid: "U_MEM", Role: 1},
		},
	}
	uc := NewGroupUsecase(nil, nil, gStore, mStore, nil, nil)

	mode, err := uc.CheckGroupAddMode(ctx, "G_DIS")
	if err != nil || mode != add_mode.AUDIT {
		t.Fatalf("expected CheckGroupAddMode AUDIT, got mode=%d err=%v", mode, err)
	}
	if _, err := uc.GetGroupDetail(ctx, "U_MEM", "G_DIS"); !grouppb.IsInvalidParam(err) {
		t.Fatalf("expected InvalidParam for disabled group, got: %v", err)
	}
	if got := gStore.findCount("G_DIS"); got != 2 {
		t.Fatalf("expected 2 direct DB FindByUuid calls without cache, got %d", got)
	}
}

func TestGroupUsecase_DirectWriteOperations(t *testing.T) {
	ctx := context.Background()

	t.Run("DismissGroup, LeaveGroup, RemoveGroupMembers, MuteMember persist directly", func(t *testing.T) {
		gStore := &fakeGroupStore{
			groups: map[string]*GroupInfo{
				"G1": {Uuid: "G1", Name: "群1", OwnerId: "U_OWNER", Status: group_status.NORMAL, MemberCnt: 3},
			},
		}
		mStore := &fakeGroupMemberStore{
			members: map[string]*GroupMember{
				"G1:U_OWNER": {GroupUuid: "G1", UserUuid: "U_OWNER", Role: 3},
				"G1:U_MEM1":  {GroupUuid: "G1", UserUuid: "U_MEM1", Role: 1},
				"G1:U_MEM2":  {GroupUuid: "G1", UserUuid: "U_MEM2", Role: 1},
			},
		}
		uc := NewGroupUsecase(nil, nil, gStore, mStore, nil, nil)

		if err := uc.MuteMember(ctx, "U_OWNER", MuteMemberRequest{GroupId: "G1", UserId: "U_MEM1", Duration: 10}); err != nil {
			t.Fatalf("MuteMember failed: %v", err)
		}
		if !mStore.members["G1:U_MEM1"].MuteUntil.Valid {
			t.Fatal("expected U_MEM1 MuteUntil set")
		}

		if err := uc.LeaveGroup(ctx, "U_MEM1", "G1"); err != nil {
			t.Fatalf("LeaveGroup failed: %v", err)
		}
		if _, ok := mStore.members["G1:U_MEM1"]; ok {
			t.Fatal("expected U_MEM1 removed on LeaveGroup")
		}

		if err := uc.RemoveGroupMembers(ctx, "U_OWNER", RemoveGroupMembersRequest{GroupId: "G1", UuidList: []string{"U_MEM2"}}); err != nil {
			t.Fatalf("RemoveGroupMembers failed: %v", err)
		}
		if _, ok := mStore.members["G1:U_MEM2"]; ok {
			t.Fatal("expected U_MEM2 removed on RemoveGroupMembers")
		}

		if err := uc.DismissGroup(ctx, "U_OWNER", "G1"); err != nil {
			t.Fatalf("DismissGroup failed: %v", err)
		}
		if gStore.groups["G1"].Status != group_status.DISMISS {
			t.Fatalf("expected group status DISMISS, got %d", gStore.groups["G1"].Status)
		}
	})
}
