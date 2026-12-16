package biz

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	grouppb "chat_server/api/gen/group"
	messagepb "chat_server/api/gen/message"
	userpb "chat_server/api/gen/user"
	grpcinfra "chat_server/internal/infra/grpc_client"
	"chat_server/internal/infra/idempotency"
	"chat_server/pkg/enum/user/user_status"
	"chat_server/pkg/event"
)

type mockSessionStore struct {
	SessionStore
	sessions            map[string]*Session
	failOnCreateWithDup bool
}

func (m *mockSessionStore) FindBySendIdAndReceiveId(_ context.Context, sendId, receiveId string) (*Session, error) {
	key := sendId + ":" + receiveId
	if s, ok := m.sessions[key]; ok {
		cpy := *s
		return &cpy, nil
	}
	return nil, nil
}

func (m *mockSessionStore) FindBySendIdAndReceiveIdUnscoped(ctx context.Context, sendId, receiveId string) (*Session, error) {
	return m.FindBySendIdAndReceiveId(ctx, sendId, receiveId)
}

func (m *mockSessionStore) CreateSession(_ context.Context, session *Session) error {
	key := session.SendId + ":" + session.ReceiveId
	if m.failOnCreateWithDup {
		m.sessions[key] = &Session{
			Uuid:      "EXISTING_SESSION_UUID",
			SendId:    session.SendId,
			ReceiveId: session.ReceiveId,
		}
		return ErrDuplicateKey
	}
	m.sessions[key] = session
	return nil
}

func TestCreateGroupSession_ConcurrentDuplicateKey(t *testing.T) {
	ctx := context.Background()
	mockStore := &mockSessionStore{
		sessions:            make(map[string]*Session),
		failOnCreateWithDup: true,
	}
	uc := NewSessionUsecase(mockStore, nil, nil)

	uuid, err := uc.CreateGroupSession(ctx, "G1001", "U1001", "TestGroup", "")
	if err != nil {
		t.Fatalf("expected nil error on duplicate key fallback, got: %v", err)
	}
	if uuid != "EXISTING_SESSION_UUID" {
		t.Fatalf("expected EXISTING_SESSION_UUID, got %s", uuid)
	}
}

type mockEventHandlerSessionStore struct {
	mu           sync.Mutex
	sessions     map[string]*Session
	deletedUuids []string
}

func newMockEventHandlerSessionStore() *mockEventHandlerSessionStore {
	return &mockEventHandlerSessionStore{
		sessions: make(map[string]*Session),
	}
}

func (m *mockEventHandlerSessionStore) FindByUuid(ctx context.Context, uuid string) (*Session, error) {
	return nil, nil
}

func (m *mockEventHandlerSessionStore) FindBySendIdAndReceiveId(ctx context.Context, sendId, receiveId string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[sendId+":"+receiveId]
	if !ok {
		return nil, nil
	}
	return sess, nil
}

func (m *mockEventHandlerSessionStore) FindBySendIdAndReceiveIdUnscoped(ctx context.Context, sendId, receiveId string) (*Session, error) {
	return m.FindBySendIdAndReceiveId(ctx, sendId, receiveId)
}

func (m *mockEventHandlerSessionStore) FindBySendIdAndTypePaged(ctx context.Context, sendId string, receiveIdPrefix string, page, pageSize int) ([]Session, int64, error) {
	return nil, 0, nil
}

func (m *mockEventHandlerSessionStore) FindBySendIdAndTypeCursor(ctx context.Context, sendId string, receiveIdPrefix, cursor string, pageSize int) (*CursorPageSessionResult, error) {
	return nil, nil
}

func (m *mockEventHandlerSessionStore) CreateSession(ctx context.Context, session *Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[session.SendId+":"+session.ReceiveId] = session
	return nil
}

func (m *mockEventHandlerSessionStore) SoftDeleteByUuids(ctx context.Context, uuids []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deletedUuids = append(m.deletedUuids, uuids...)
	return nil
}

func (m *mockEventHandlerSessionStore) SoftDeleteByUsers(ctx context.Context, userUuids []string) error {
	return nil
}

func (m *mockEventHandlerSessionStore) UpdatePinStatus(ctx context.Context, uuid string, isPinned bool) error {
	return nil
}

func (m *mockEventHandlerSessionStore) UpdateByReceiveId(ctx context.Context, receiveId string, updates map[string]interface{}) error {
	return nil
}

func (m *mockEventHandlerSessionStore) UpdateLastMessage(ctx context.Context, sendId, receiveId, content string, msgType int8, msgTime time.Time, seqId int64) (bool, error) {
	return true, nil
}

var _ SessionStore = (*mockEventHandlerSessionStore)(nil)

func TestSessionEventHandler_GroupMemberRemoved(t *testing.T) {
	mockStore := newMockEventHandlerSessionStore()
	mockStore.sessions["user_1:G888"] = &Session{Uuid: "S_1", SendId: "user_1", ReceiveId: "G888"}
	mockStore.sessions["user_2:G888"] = &Session{Uuid: "S_2", SendId: "user_2", ReceiveId: "G888"}
	mockStore.sessions["user_3:G888"] = &Session{Uuid: "S_3", SendId: "user_3", ReceiveId: "G888"}

	handler := NewSessionEventHandler(mockStore, nil)

	payload, err := json.Marshal(event.GroupMemberRemovedEvent{
		GroupId:     "G888",
		OperatorId:  "admin",
		MemberUuids: []string{"user_1", "user_2"},
	})
	if err != nil {
		t.Fatalf("marshal error: %v", err)
	}

	err = handler.Handle(context.Background(), event.EventGroupMemberRemoved, payload)
	if err != nil {
		t.Fatalf("Handle returned error: %v", err)
	}

	if len(mockStore.deletedUuids) != 2 {
		t.Fatalf("expected 2 deleted session uuids, got %d", len(mockStore.deletedUuids))
	}
	expectedMap := map[string]bool{"S_1": true, "S_2": true}
	for _, id := range mockStore.deletedUuids {
		if !expectedMap[id] {
			t.Errorf("unexpected deleted uuid: %s", id)
		}
	}
}

func TestSessionEventHandler_GroupMemberLeft(t *testing.T) {
	mockStore := newMockEventHandlerSessionStore()
	mockStore.sessions["user_1:G888"] = &Session{Uuid: "S_1", SendId: "user_1", ReceiveId: "G888"}

	handler := NewSessionEventHandler(mockStore, nil)

	payload, err := json.Marshal(event.GroupMemberLeftEvent{
		GroupId: "G888",
		UserId:  "user_1",
	})
	if err != nil {
		t.Fatalf("marshal error: %v", err)
	}

	err = handler.Handle(context.Background(), event.EventGroupMemberLeft, payload)
	if err != nil {
		t.Fatalf("Handle returned error: %v", err)
	}

	if len(mockStore.deletedUuids) != 1 || mockStore.deletedUuids[0] != "S_1" {
		t.Fatalf("expected deleted uuid [S_1], got %v", mockStore.deletedUuids)
	}
}

func TestSessionEventHandler_GroupMemberRemoved_NotFound_Idempotent(t *testing.T) {
	mockStore := newMockEventHandlerSessionStore()
	handler := NewSessionEventHandler(mockStore, nil)

	payload, _ := json.Marshal(event.GroupMemberRemovedEvent{
		GroupId:     "G888",
		OperatorId:  "admin",
		MemberUuids: []string{"non_existent_user"},
	})

	err := handler.Handle(context.Background(), event.EventGroupMemberRemoved, payload)
	if err != nil {
		t.Fatalf("expected nil error for idempotent handling, got: %v", err)
	}
	if len(mockStore.deletedUuids) != 0 {
		t.Fatalf("expected 0 deleted uuids, got %d", len(mockStore.deletedUuids))
	}
}

func TestSessionEventHandler_FriendBlocked(t *testing.T) {
	mockStore := newMockEventHandlerSessionStore()
	mockStore.sessions["U1:U2"] = &Session{Uuid: "S_12", SendId: "U1", ReceiveId: "U2"}
	mockStore.sessions["U2:U1"] = &Session{Uuid: "S_21", SendId: "U2", ReceiveId: "U1"}
	mockStore.sessions["U1:U3"] = &Session{Uuid: "S_13", SendId: "U1", ReceiveId: "U3"}

	handler := NewSessionEventHandler(mockStore, nil)

	payload, err := json.Marshal(event.FriendBlockedEvent{
		UserId:   "U1",
		FriendId: "U2",
	})
	if err != nil {
		t.Fatalf("marshal error: %v", err)
	}

	if err := handler.Handle(context.Background(), event.EventFriendBlocked, payload); err != nil {
		t.Fatalf("Handle returned error: %v", err)
	}

	if len(mockStore.deletedUuids) != 2 {
		t.Fatalf("expected 2 deleted session uuids, got %d (%v)", len(mockStore.deletedUuids), mockStore.deletedUuids)
	}
	deleted := make(map[string]bool, len(mockStore.deletedUuids))
	for _, id := range mockStore.deletedUuids {
		deleted[id] = true
	}
	if !deleted["S_12"] || !deleted["S_21"] {
		t.Fatalf("expected both directions [S_12, S_21] deleted, got %v", mockStore.deletedUuids)
	}
	if deleted["S_13"] {
		t.Fatalf("expected unrelated session S_13 not to be deleted")
	}
}

func TestSessionEventHandler_FriendBlocked_NotFound_Idempotent(t *testing.T) {
	mockStore := newMockEventHandlerSessionStore()
	handler := NewSessionEventHandler(mockStore, nil)

	payload, err := json.Marshal(event.FriendBlockedEvent{
		UserId:   "U1",
		FriendId: "U2",
	})
	if err != nil {
		t.Fatalf("marshal error: %v", err)
	}

	if err := handler.Handle(context.Background(), event.EventFriendBlocked, payload); err != nil {
		t.Fatalf("expected nil error for idempotent handling, got: %v", err)
	}
	if len(mockStore.deletedUuids) != 0 {
		t.Fatalf("expected 0 deleted uuids, got %d", len(mockStore.deletedUuids))
	}
}

type mockGroupClient struct {
	grouppb.GroupServiceClient
	checkMemberFn    func(ctx context.Context, in *grouppb.CheckGroupMemberRequest) (*grouppb.CheckGroupMemberResponse, error)
	getDetailFn      func(ctx context.Context, in *grouppb.GetGroupDetailRequest) (*grouppb.GetGroupDetailResponse, error)
	listMemberIdsFn  func(ctx context.Context, in *grouppb.ListGroupMemberIdsRequest) (*grouppb.ListGroupMemberIdsResponse, error)
	checkMemberCalls atomic.Int32
	getDetailCalls   atomic.Int32
	listMemberCalls  atomic.Int32
}

func (m *mockGroupClient) CheckGroupMember(ctx context.Context, in *grouppb.CheckGroupMemberRequest, opts ...grpc.CallOption) (*grouppb.CheckGroupMemberResponse, error) {
	m.checkMemberCalls.Add(1)
	if m.checkMemberFn != nil {
		return m.checkMemberFn(ctx, in)
	}
	return &grouppb.CheckGroupMemberResponse{IsMember: true}, nil
}

func (m *mockGroupClient) GetGroupDetail(ctx context.Context, in *grouppb.GetGroupDetailRequest, opts ...grpc.CallOption) (*grouppb.GetGroupDetailResponse, error) {
	m.getDetailCalls.Add(1)
	if m.getDetailFn != nil {
		return m.getDetailFn(ctx, in)
	}
	return &grouppb.GetGroupDetailResponse{GroupId: in.GroupId, GroupName: "TestGroup"}, nil
}

func (m *mockGroupClient) ListGroupMemberIds(ctx context.Context, in *grouppb.ListGroupMemberIdsRequest, opts ...grpc.CallOption) (*grouppb.ListGroupMemberIdsResponse, error) {
	m.listMemberCalls.Add(1)
	if m.listMemberIdsFn != nil {
		return m.listMemberIdsFn(ctx, in)
	}
	return &grouppb.ListGroupMemberIdsResponse{}, nil
}

type mockCountingUserClient struct {
	userpb.UserServiceClient
	getStatusFn func(ctx context.Context, in *userpb.GetUserStatusRequest) (*userpb.GetUserStatusResponse, error)
	calls       atomic.Int32
}

func (m *mockCountingUserClient) GetUserStatus(ctx context.Context, in *userpb.GetUserStatusRequest, opts ...grpc.CallOption) (*userpb.GetUserStatusResponse, error) {
	m.calls.Add(1)
	if m.getStatusFn != nil {
		return m.getStatusFn(ctx, in)
	}
	return &userpb.GetUserStatusResponse{Status: int32(user_status.NORMAL)}, nil
}

type mockFullSessionStore struct {
	mu           sync.Mutex
	byPair       map[string]*Session
	byUuid       map[string]*Session
	deletedUuids []string
	deletedUsers []string
}

func newMockFullSessionStore() *mockFullSessionStore {
	return &mockFullSessionStore{
		byPair: make(map[string]*Session),
		byUuid: make(map[string]*Session),
	}
}

func (m *mockFullSessionStore) put(s *Session) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cpy := *s
	m.byPair[s.SendId+":"+s.ReceiveId] = &cpy
	m.byUuid[s.Uuid] = &cpy
}

func (m *mockFullSessionStore) FindByUuid(_ context.Context, uuid string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.byUuid[uuid]; ok {
		cpy := *s
		return &cpy, nil
	}
	return nil, messagepb.ErrorSessionNotFound("会话不存在")
}

func (m *mockFullSessionStore) FindBySendIdAndReceiveId(_ context.Context, sendId, receiveId string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.byPair[sendId+":"+receiveId]; ok {
		cpy := *s
		return &cpy, nil
	}
	return nil, messagepb.ErrorSessionNotFound("会话不存在")
}

func (m *mockFullSessionStore) FindBySendIdAndReceiveIdUnscoped(ctx context.Context, sendId, receiveId string) (*Session, error) {
	return m.FindBySendIdAndReceiveId(ctx, sendId, receiveId)
}

func (m *mockFullSessionStore) FindBySendIdAndTypePaged(context.Context, string, string, int, int) ([]Session, int64, error) {
	return nil, 0, nil
}

func (m *mockFullSessionStore) FindBySendIdAndTypeCursor(context.Context, string, string, string, int) (*CursorPageSessionResult, error) {
	return nil, nil
}

func (m *mockFullSessionStore) CreateSession(_ context.Context, session *Session) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cpy := *session
	m.byPair[session.SendId+":"+session.ReceiveId] = &cpy
	m.byUuid[session.Uuid] = &cpy
	return nil
}

func (m *mockFullSessionStore) SoftDeleteByUuids(_ context.Context, uuids []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range uuids {
		m.deletedUuids = append(m.deletedUuids, id)
		if s, ok := m.byUuid[id]; ok {
			delete(m.byPair, s.SendId+":"+s.ReceiveId)
			delete(m.byUuid, id)
		}
	}
	return nil
}

func (m *mockFullSessionStore) SoftDeleteByUsers(_ context.Context, userUuids []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deletedUsers = append(m.deletedUsers, userUuids...)
	return nil
}

func (m *mockFullSessionStore) UpdatePinStatus(context.Context, string, bool) error { return nil }
func (m *mockFullSessionStore) UpdateByReceiveId(context.Context, string, map[string]interface{}) error {
	return nil
}
func (m *mockFullSessionStore) UpdateLastMessage(context.Context, string, string, string, int8, time.Time, int64) (bool, error) {
	return true, nil
}

var _ SessionStore = (*mockFullSessionStore)(nil)

func TestCheckTargetStatus_DirectGRPC(t *testing.T) {
	ctx := context.Background()

	t.Run("user target status queries user_service directly", func(t *testing.T) {
		oldUserClient := grpcinfra.UserClient
		t.Cleanup(func() { grpcinfra.UserClient = oldUserClient })

		userCli := &mockCountingUserClient{
			getStatusFn: func(_ context.Context, in *userpb.GetUserStatusRequest) (*userpb.GetUserStatusResponse, error) {
				switch in.UserId {
				case "U2001":
					return &userpb.GetUserStatusResponse{Status: int32(user_status.NORMAL)}, nil
				case "U2002":
					return &userpb.GetUserStatusResponse{Status: int32(user_status.DISABLE)}, nil
				case "U_MISS":
					return nil, status.Error(codes.NotFound, "not found")
				default:
					return &userpb.GetUserStatusResponse{Status: int32(user_status.NORMAL)}, nil
				}
			},
		}
		grpcinfra.UserClient = userCli

		uc := NewSessionUsecase(newMockFullSessionStore(), nil, nil)

		if err := uc.checkTargetStatus(ctx, "U1", "U2001"); err != nil {
			t.Fatalf("unexpected error for normal user: %v", err)
		}
		if err := uc.checkTargetStatus(ctx, "U1", "U2002"); !messagepb.IsForbidden(err) {
			t.Fatalf("expected Forbidden for disabled user, got %v", err)
		}
		if err := uc.checkTargetStatus(ctx, "U1", "U_MISS"); !kerrors.IsNotFound(err) {
			t.Fatalf("expected NotFound for missing user, got %v", err)
		}
		if userCli.calls.Load() != 3 {
			t.Fatalf("expected 3 direct gRPC calls, got %d", userCli.calls.Load())
		}
	})

	t.Run("group target status queries group_service directly", func(t *testing.T) {
		oldGroupClient := grpcinfra.GroupClient
		t.Cleanup(func() { grpcinfra.GroupClient = oldGroupClient })

		groupCli := &mockGroupClient{
			getDetailFn: func(_ context.Context, in *grouppb.GetGroupDetailRequest) (*grouppb.GetGroupDetailResponse, error) {
				switch in.UserId {
				case "U_KICKED":
					return nil, grouppb.ErrorNotGroupMember("你不是该群成员")
				case "U_DENIED":
					return nil, status.Error(codes.PermissionDenied, "permission denied")
				default:
					return &grouppb.GetGroupDetailResponse{GroupId: in.GroupId, GroupName: "ValidGroup"}, nil
				}
			},
		}
		grpcinfra.GroupClient = groupCli

		uc := NewSessionUsecase(newMockFullSessionStore(), nil, nil)

		if err := uc.checkTargetStatus(ctx, "U_KICKED", "G3002"); !kerrors.IsForbidden(err) {
			t.Fatalf("expected Forbidden for U_KICKED, got %v", err)
		}
		if err := uc.checkTargetStatus(ctx, "U_DENIED", "G3002"); status.Code(err) != codes.PermissionDenied {
			t.Fatalf("expected PermissionDenied for U_DENIED, got %v", err)
		}
		if err := uc.checkTargetStatus(ctx, "U_VALID", "G3002"); err != nil {
			t.Fatalf("expected valid member to succeed, got %v", err)
		}
		if groupCli.getDetailCalls.Load() != 3 {
			t.Fatalf("expected 3 direct GetGroupDetail calls, got %d", groupCli.getDetailCalls.Load())
		}
	})

	t.Run("rejects empty or invalid target prefix", func(t *testing.T) {
		uc := NewSessionUsecase(newMockFullSessionStore(), nil, nil)
		if err := uc.checkTargetStatus(ctx, "U1", ""); !messagepb.IsInvalidParam(err) {
			t.Fatalf("expected InvalidParam for empty target, got %v", err)
		}
		if err := uc.checkTargetStatus(ctx, "U1", "X999"); !messagepb.IsInvalidParam(err) {
			t.Fatalf("expected InvalidParam for invalid target prefix, got %v", err)
		}
	})
}

func TestCheckOpenSessionAllowed_GroupNonMember(t *testing.T) {
	ctx := context.Background()
	oldGroupClient := grpcinfra.GroupClient
	t.Cleanup(func() { grpcinfra.GroupClient = oldGroupClient })

	groupCli := &mockGroupClient{
		checkMemberFn: func(_ context.Context, in *grouppb.CheckGroupMemberRequest) (*grouppb.CheckGroupMemberResponse, error) {
			return &grouppb.CheckGroupMemberResponse{IsMember: false}, nil
		},
	}
	grpcinfra.GroupClient = groupCli

	uc := NewSessionUsecase(newMockFullSessionStore(), nil, nil)
	allowed, err := uc.CheckOpenSessionAllowed(ctx, "U_OUTSIDER", "G3001")
	if allowed || !messagepb.IsForbidden(err) {
		t.Fatalf("expected allowed=false Forbidden for non-member, got allowed=%v err=%v", allowed, err)
	}
	if groupCli.checkMemberCalls.Load() != 1 {
		t.Fatalf("expected CheckGroupMember to be called once, got %d", groupCli.checkMemberCalls.Load())
	}
}

func TestCheckOpenSessionAllowed_RejectsUnidirectionalDelete(t *testing.T) {
	ctx := context.Background()
	oldFriendshipClient := grpcinfra.FriendshipClient
	t.Cleanup(func() { grpcinfra.FriendshipClient = oldFriendshipClient })

	grpcinfra.FriendshipClient = &mockFriendshipClient{status: 4}

	uc := NewSessionUsecase(newMockFullSessionStore(), nil, nil)
	allowed, err := uc.CheckOpenSessionAllowed(ctx, "U_SENDER", "U_TARGET")
	if allowed {
		t.Fatal("expected allowed=false for fsStatus=4 (unidirectional delete)")
	}
	if !messagepb.IsForbidden(err) {
		t.Fatalf("expected Forbidden for fsStatus=4, got %v", err)
	}
}

func TestOpenSession_EmptyClientTokenDoesNotReplayDeletedSession(t *testing.T) {
	ctx := context.Background()

	t.Run("empty ClientToken bypasses idempStore and never replays deleted session", func(t *testing.T) {
		store := newMockFullSessionStore()
		idempStore := idempotency.NewMemoryStore()

		uc := NewSessionUsecase(store, nil, idempStore)
		store.put(&Session{Uuid: "S_OLD", SendId: "U1", ReceiveId: "U2"})

		sid1, err := uc.OpenSession(ctx, "U1", OpenSessionRequest{ReceiveId: "U2", ClientToken: ""})
		if err != nil {
			t.Fatalf("first OpenSession failed: %v", err)
		}
		if sid1 != "S_OLD" {
			t.Fatalf("expected S_OLD, got %s", sid1)
		}
		if idempStore.Len() != 0 {
			t.Fatalf("OpenSession without ClientToken must not write to idempStore, got %d records", idempStore.Len())
		}

		if err := uc.DeleteSession(ctx, "U1", "S_OLD"); err != nil {
			t.Fatalf("DeleteSession failed: %v", err)
		}

		sid2, err := uc.OpenSession(ctx, "U1", OpenSessionRequest{ReceiveId: "U2", ClientToken: ""})
		if err != nil {
			t.Fatalf("second OpenSession failed: %v", err)
		}
		if sid2 == "" || sid2 == "S_OLD" {
			t.Fatalf("expected brand new session UUID after deletion, got %q", sid2)
		}
		if idempStore.Len() != 0 {
			t.Fatalf("expected still 0 idempStore records when ClientToken is empty, got %d", idempStore.Len())
		}
	})

	t.Run("non-empty ClientToken replays via idempStore", func(t *testing.T) {
		store := newMockFullSessionStore()
		idempStore := idempotency.NewMemoryStore()

		uc := NewSessionUsecase(store, nil, idempStore)

		sidTok1, err := uc.OpenSession(ctx, "U1", OpenSessionRequest{ReceiveId: "U2", ClientToken: "req-tok-1"})
		if err != nil {
			t.Fatalf("OpenSession with ClientToken failed: %v", err)
		}
		if sidTok1 == "" {
			t.Fatal("expected non-empty session UUID")
		}
		rec, ok := idempStore.Get("U1", "OpenSession", "req-tok-1")
		if !ok || rec.Status != idempotency.StatusSuccess {
			t.Fatalf("expected SUCCESS idempStore record for OpenSession, got ok=%v rec=%v", ok, rec)
		}

		if err := uc.DeleteSession(ctx, "U1", sidTok1); err != nil {
			t.Fatalf("DeleteSession failed: %v", err)
		}

		sidTok2, err := uc.OpenSession(ctx, "U1", OpenSessionRequest{ReceiveId: "U2", ClientToken: "req-tok-1"})
		if err != nil || sidTok2 != sidTok1 {
			t.Fatalf("expected idempotent replay %s from idempStore, got %s (err=%v)", sidTok1, sidTok2, err)
		}

		sidOtherUser, err := uc.OpenSession(ctx, "U3", OpenSessionRequest{ReceiveId: "U2", ClientToken: "req-tok-1"})
		if err != nil {
			t.Fatalf("OpenSession for U3 failed: %v", err)
		}
		if sidOtherUser == "" || sidOtherUser == sidTok1 {
			t.Fatalf("expected distinct session for U3 with same token, got %q (same as U1=%q)", sidOtherUser, sidTok1)
		}

		idempStore.Seed(&idempotency.Record{
			UserID:         "U1",
			Operation:      "OpenSession",
			IdempotencyKey: "req-tok-in-progress",
			Status:         idempotency.StatusProcessing,
		})
		_, err = uc.OpenSession(ctx, "U1", OpenSessionRequest{ReceiveId: "U2", ClientToken: "req-tok-in-progress"})
		if err == nil {
			t.Fatal("expected error for in-progress OpenSession, got nil")
		}
		ke := kerrors.FromError(err)
		if ke.Code != http.StatusTooManyRequests || ke.Reason != "IDEMPOTENCY_PROCESSING" {
			t.Fatalf("expected 429 IDEMPOTENCY_PROCESSING, got code=%d reason=%s err=%v", ke.Code, ke.Reason, err)
		}
	})
}

func TestSessionEventHandler_LifecycleEvents(t *testing.T) {
	ctx := context.Background()

	t.Run("EventGroupCreated and EventGroupJoined create sessions", func(t *testing.T) {
		store := newMockFullSessionStore()
		h := NewSessionEventHandler(store, newMockRouteStore())

		createdPayload, _ := json.Marshal(event.GroupCreatedEvent{GroupId: "G100", OwnerId: "U1", GroupName: "New"})
		if err := h.Handle(ctx, event.EventGroupCreated, createdPayload); err != nil {
			t.Fatalf("Handle EventGroupCreated failed: %v", err)
		}
		if _, err := store.FindBySendIdAndReceiveId(ctx, "U1", "G100"); err != nil {
			t.Fatalf("expected owner session created, got err=%v", err)
		}

		joinedPayload, _ := json.Marshal(event.GroupJoinedEvent{GroupId: "G100", UserId: "U2", GroupName: "New"})
		if err := h.Handle(ctx, event.EventGroupJoined, joinedPayload); err != nil {
			t.Fatalf("Handle EventGroupJoined failed: %v", err)
		}
		if _, err := store.FindBySendIdAndReceiveId(ctx, "U2", "G100"); err != nil {
			t.Fatalf("expected joined member session created, got err=%v", err)
		}
	})

	t.Run("EventGroupDismissed deletes group sessions", func(t *testing.T) {
		store := newMockFullSessionStore()
		h := NewSessionEventHandler(store, nil)

		payload, _ := json.Marshal(event.GroupDismissedEvent{GroupId: "G102"})
		if err := h.Handle(ctx, event.EventGroupDismissed, payload); err != nil {
			t.Fatalf("Handle EventGroupDismissed failed: %v", err)
		}
		if len(store.deletedUsers) != 1 || store.deletedUsers[0] != "G102" {
			t.Fatalf("expected SoftDeleteByUsers([G102]), got %v", store.deletedUsers)
		}
	})

	t.Run("EventFriendDeleted deletes only actor side session", func(t *testing.T) {
		store := newMockFullSessionStore()
		store.put(&Session{Uuid: "S_12", SendId: "U1", ReceiveId: "U2"})
		store.put(&Session{Uuid: "S_21", SendId: "U2", ReceiveId: "U1"})
		h := NewSessionEventHandler(store, nil)

		payload, _ := json.Marshal(event.FriendDeletedEvent{UserId: "U1", FriendId: "U2"})
		if err := h.Handle(ctx, event.EventFriendDeleted, payload); err != nil {
			t.Fatalf("Handle EventFriendDeleted failed: %v", err)
		}
		if len(store.deletedUuids) != 1 || store.deletedUuids[0] != "S_12" {
			t.Fatalf("expected only S_12 deleted, got %v", store.deletedUuids)
		}
		if _, err := store.FindBySendIdAndReceiveId(ctx, "U2", "U1"); err != nil {
			t.Fatalf("expected other side session S_21 to survive, got err=%v", err)
		}
	})
}
