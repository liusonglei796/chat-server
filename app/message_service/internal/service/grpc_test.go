package service

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/transport"
	"google.golang.org/grpc"

	messagepb "chat_server/api/gen/message"
	userpb "chat_server/api/gen/user"
	"chat_server/app/message_service/internal/biz"
	grpcinfra "chat_server/internal/infra/grpc_client"
	"chat_server/internal/infra/jwt"
)

type mockMsgStore struct {
	syncMessages []biz.Message
}

func (m *mockMsgStore) FindByUserIdsPaged(ctx context.Context, userOneId, userTwoId string, page, pageSize int) ([]biz.Message, int64, error) {
	return nil, 0, nil
}
func (m *mockMsgStore) FindByUserIdsCursor(ctx context.Context, userOneId, userTwoId, cursor string, pageSize int) (*biz.CursorPageMessageResult, error) {
	return nil, nil
}
func (m *mockMsgStore) FindByGroupIdPaged(ctx context.Context, groupId string, page, pageSize int) ([]biz.Message, int64, error) {
	return nil, 0, nil
}
func (m *mockMsgStore) FindByGroupIdCursor(ctx context.Context, groupId, cursor string, pageSize int) (*biz.CursorPageMessageResult, error) {
	return nil, nil
}
func (m *mockMsgStore) FindBySessionIdCursor(ctx context.Context, sessionId, cursor string, pageSize int) (*biz.CursorPageMessageResult, error) {
	return &biz.CursorPageMessageResult{}, nil
}
func (m *mockMsgStore) FindBySessionIdSync(ctx context.Context, sessionId string, afterSeq int64, limit int) ([]biz.Message, error) {
	return m.syncMessages, nil
}
func (m *mockMsgStore) GetMaxSeqBySessionId(ctx context.Context, sessionId string) (int64, error) {
	return 0, nil
}
func (m *mockMsgStore) NextSeq(ctx context.Context, sessionId string) (int64, error) {
	return 1, nil
}
func (m *mockMsgStore) FindByUuid(ctx context.Context, uuid string) (*biz.Message, error) {
	return nil, nil
}
func (m *mockMsgStore) UpdateContent(ctx context.Context, uuid, content string, msgType int8) (bool, error) {
	return true, nil
}
func (m *mockMsgStore) Create(ctx context.Context, message *biz.Message) error {
	return nil
}

type mockSessStore struct{}

func (s *mockSessStore) FindByUuid(ctx context.Context, uuid string) (*biz.Session, error) {
	return nil, nil
}
func (s *mockSessStore) FindBySendIdAndReceiveId(ctx context.Context, sendId, receiveId string) (*biz.Session, error) {
	return nil, messagepb.ErrorSessionNotFound("会话不存在")
}
func (s *mockSessStore) FindBySendIdAndReceiveIdUnscoped(ctx context.Context, sendId, receiveId string) (*biz.Session, error) {
	return nil, messagepb.ErrorSessionNotFound("会话不存在")
}
func (s *mockSessStore) FindBySendIdAndTypePaged(ctx context.Context, sendId string, receiveIdPrefix string, page, pageSize int) ([]biz.Session, int64, error) {
	return nil, 0, nil
}
func (s *mockSessStore) FindBySendIdAndTypeCursor(ctx context.Context, sendId string, receiveIdPrefix, cursor string, pageSize int) (*biz.CursorPageSessionResult, error) {
	return nil, nil
}
func (s *mockSessStore) CreateSession(ctx context.Context, session *biz.Session) error {
	return nil
}
func (s *mockSessStore) SoftDeleteByUuids(ctx context.Context, uuids []string) error {
	return nil
}
func (s *mockSessStore) SoftDeleteByUsers(ctx context.Context, userUuids []string) error {
	return nil
}
func (s *mockSessStore) UpdatePinStatus(ctx context.Context, uuid string, isPinned bool) error {
	return nil
}
func (s *mockSessStore) UpdateByReceiveId(ctx context.Context, receiveId string, updates map[string]interface{}) error {
	return nil
}
func (s *mockSessStore) UpdateLastMessage(ctx context.Context, sendId, receiveId, content string, msgType int8, msgTime time.Time, seqId int64) (bool, error) {
	return true, nil
}

type mockUserClient struct {
	userpb.UserServiceClient
}

func (m *mockUserClient) BatchGetPublicUserInfo(ctx context.Context, in *userpb.BatchGetPublicUserInfoRequest, opts ...grpc.CallOption) (*userpb.BatchGetPublicUserInfoResponse, error) {
	return &userpb.BatchGetPublicUserInfoResponse{}, nil
}

func TestMain(m *testing.M) {
	oldUserClient := grpcinfra.UserClient
	grpcinfra.UserClient = &mockUserClient{}
	code := m.Run()
	grpcinfra.UserClient = oldUserClient
	os.Exit(code)
}

func TestGrpcGetMessages_AfterSeq(t *testing.T) {
	msgStore := &mockMsgStore{
		syncMessages: []biz.Message{
			{
				Uuid:      "M1001",
				SessionId: "P_U1001_U1002",
				SendId:    "U1001",
				ReceiveId: "U1002",
				Content:   "hello seq 1",
				SeqId:     1,
			},
			{
				Uuid:      "M1002",
				SessionId: "P_U1001_U1002",
				SendId:    "U1002",
				ReceiveId: "U1001",
				Content:   "world seq 2",
				SeqId:     2,
			},
		},
	}
	sessStore := &mockSessStore{}
	msgUC := biz.NewMessageUsecase(msgStore, sessStore, nil, nil)
	sessUC := biz.NewSessionUsecase(sessStore, msgStore, nil)
	server := NewMessageService(msgUC, sessUC)

	ctx := context.Background()

	t.Run("Sync after_seq:0 for private chat", func(t *testing.T) {
		resp, err := server.GetMessages(ctx, &messagepb.GetMessagesRequest{
			RequesterId: "U1001",
			TargetId:    "U1002",
			Cursor:      "after_seq:0",
			PageSize:    10,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if len(resp.List) != 2 {
			t.Fatalf("expected 2 messages, got %d", len(resp.List))
		}
		if resp.List[0].SeqId != 1 || resp.List[1].SeqId != 2 {
			t.Fatalf("expected seqIds 1 and 2, got %d and %d", resp.List[0].SeqId, resp.List[1].SeqId)
		}
		if resp.NextCursor != "after_seq:2" {
			t.Fatalf("expected NextCursor 'after_seq:2', got %q", resp.NextCursor)
		}
		if resp.HasMore {
			t.Fatalf("expected HasMore to be false, got true")
		}
	})

	t.Run("Sync after_seq with empty list maintains cursor", func(t *testing.T) {
		emptyStore := &mockMsgStore{}
		emptyMsgUC := biz.NewMessageUsecase(emptyStore, sessStore, nil, nil)
		emptyServer := NewMessageService(emptyMsgUC, sessUC)

		resp, err := emptyServer.GetMessages(ctx, &messagepb.GetMessagesRequest{
			RequesterId: "U1001",
			TargetId:    "U1002",
			Cursor:      "after_seq:5",
			PageSize:    10,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if len(resp.List) != 0 {
			t.Fatalf("expected 0 messages, got %d", len(resp.List))
		}
		if resp.NextCursor != "after_seq:5" {
			t.Fatalf("expected NextCursor 'after_seq:5', got %q", resp.NextCursor)
		}
		if resp.HasMore {
			t.Fatalf("expected HasMore to be false")
		}
	})
}

type testHeader struct {
	h http.Header
}

func (th *testHeader) Get(key string) string      { return th.h.Get(key) }
func (th *testHeader) Set(key, value string)      { th.h.Set(key, value) }
func (th *testHeader) Add(key, value string)      { th.h.Add(key, value) }
func (th *testHeader) Values(key string) []string { return th.h.Values(key) }
func (th *testHeader) Keys() []string {
	keys := make([]string, 0, len(th.h))
	for k := range th.h {
		keys = append(keys, k)
	}
	return keys
}

type testTransport struct {
	header http.Header
}

func (tt *testTransport) Kind() transport.Kind            { return transport.KindHTTP }
func (tt *testTransport) Endpoint() string                { return "127.0.0.1:8006" }
func (tt *testTransport) Operation() string               { return "/message.MessageService/SendMessage" }
func (tt *testTransport) RequestHeader() transport.Header { return &testHeader{h: tt.header} }
func (tt *testTransport) ReplyHeader() transport.Header   { return &testHeader{h: make(http.Header)} }

func TestSendMessage_InvalidAuthorizationDoesNotFallback(t *testing.T) {
	jwt.Init("test-secret-key-1234567890123456", 60, 24)

	sessStore := &mockSessStore{}
	msgStore := &mockMsgStore{}
	msgUC := biz.NewMessageUsecase(msgStore, sessStore, nil, nil)
	sessUC := biz.NewSessionUsecase(sessStore, msgStore, nil)
	server := NewMessageService(msgUC, sessUC)

	h := make(http.Header)
	h.Set("Authorization", "Bearer invalid-token")
	h.Set("X-User-Id", "U1001")
	ctx := transport.NewServerContext(context.Background(), &testTransport{header: h})

	_, err := server.SendMessage(ctx, &messagepb.SendMessageRequest{
		SendId:    "U1001",
		ReceiveId: "U1002",
		Content:   "spoofed",
	})
	if err == nil {
		t.Fatalf("expected error for invalid Authorization header, got nil")
	}
	ke := kerrors.FromError(err)
	if ke == nil || ke.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got %v", err)
	}
}
