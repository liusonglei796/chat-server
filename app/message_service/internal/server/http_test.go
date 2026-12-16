package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	messagepb "chat_server/api/gen/message"
	"chat_server/app/message_service/internal/biz"
	"chat_server/app/message_service/internal/service"
	"chat_server/internal/infra/config"
	"chat_server/internal/infra/jwt"
)

type stubMsgStore struct {
	syncMessages []biz.Message
}

func (m *stubMsgStore) FindByUserIdsPaged(context.Context, string, string, int, int) ([]biz.Message, int64, error) {
	return nil, 0, nil
}
func (m *stubMsgStore) FindByUserIdsCursor(context.Context, string, string, string, int) (*biz.CursorPageMessageResult, error) {
	return nil, nil
}
func (m *stubMsgStore) FindByGroupIdPaged(context.Context, string, int, int) ([]biz.Message, int64, error) {
	return nil, 0, nil
}
func (m *stubMsgStore) FindByGroupIdCursor(context.Context, string, string, int) (*biz.CursorPageMessageResult, error) {
	return nil, nil
}
func (m *stubMsgStore) FindBySessionIdCursor(context.Context, string, string, int) (*biz.CursorPageMessageResult, error) {
	return &biz.CursorPageMessageResult{}, nil
}
func (m *stubMsgStore) FindBySessionIdSync(context.Context, string, int64, int) ([]biz.Message, error) {
	return m.syncMessages, nil
}
func (m *stubMsgStore) GetMaxSeqBySessionId(context.Context, string) (int64, error) {
	return 0, nil
}
func (m *stubMsgStore) NextSeq(context.Context, string) (int64, error) {
	return 1, nil
}
func (m *stubMsgStore) FindByUuid(context.Context, string) (*biz.Message, error) {
	return nil, nil
}
func (m *stubMsgStore) UpdateContent(context.Context, string, string, int8) (bool, error) {
	return true, nil
}
func (m *stubMsgStore) Create(context.Context, *biz.Message) error {
	return nil
}

type stubSessStore struct{}

func (s *stubSessStore) FindByUuid(context.Context, string) (*biz.Session, error) {
	return nil, nil
}
func (s *stubSessStore) FindBySendIdAndReceiveId(context.Context, string, string) (*biz.Session, error) {
	return nil, messagepb.ErrorSessionNotFound("会话不存在")
}
func (s *stubSessStore) FindBySendIdAndReceiveIdUnscoped(context.Context, string, string) (*biz.Session, error) {
	return nil, messagepb.ErrorSessionNotFound("会话不存在")
}
func (s *stubSessStore) FindBySendIdAndTypePaged(context.Context, string, string, int, int) ([]biz.Session, int64, error) {
	return nil, 0, nil
}
func (s *stubSessStore) FindBySendIdAndTypeCursor(context.Context, string, string, string, int) (*biz.CursorPageSessionResult, error) {
	return nil, nil
}
func (s *stubSessStore) CreateSession(context.Context, *biz.Session) error {
	return nil
}
func (s *stubSessStore) SoftDeleteByUuids(context.Context, []string) error {
	return nil
}
func (s *stubSessStore) SoftDeleteByUsers(context.Context, []string) error {
	return nil
}
func (s *stubSessStore) UpdatePinStatus(context.Context, string, bool) error {
	return nil
}
func (s *stubSessStore) UpdateByReceiveId(context.Context, string, map[string]interface{}) error {
	return nil
}
func (s *stubSessStore) UpdateLastMessage(context.Context, string, string, string, int8, time.Time, int64) (bool, error) {
	return true, nil
}

func newTestHTTPServer(t *testing.T) http.Handler {
	t.Helper()
	const testSecret = "test-secret-key-1234567890123456"
	jwt.Init(testSecret, 60, 24)
	msgStore := &stubMsgStore{
		syncMessages: []biz.Message{
			{
				Uuid:      "M1001",
				SessionId: "P_U1001_U1002",
				SendId:    "U1001",
				ReceiveId: "U1002",
				Content:   "hello http",
				SeqId:     1,
			},
		},
	}
	sessStore := &stubSessStore{}
	msgUC := biz.NewMessageUsecase(msgStore, sessStore, nil, nil)
	sessUC := biz.NewSessionUsecase(sessStore, msgStore, nil)
	svc := service.NewMessageService(msgUC, sessUC)
	return NewHTTPServer(
		svc,
		&config.Config{JWTConfig: config.JWTConfig{Secret: testSecret}},
	)
}

func TestNewHTTPServer_MessagesAndRules(t *testing.T) {
	h := newTestHTTPServer(t)

	unauthReq := httptest.NewRequest(http.MethodGet, "/messages?target_id=U1002&cursor=after_seq:0&page_size=10", nil)
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, unauthReq)
	assert.Equal(t, http.StatusUnauthorized, unauthRec.Code)
	assert.Empty(t, unauthRec.Header().Get("Access-Control-Allow-Origin"))

	badAuthReq := httptest.NewRequest(http.MethodGet, "/messages?targetId=U1002&cursor=after_seq:0&pageSize=10", nil)
	badAuthReq.Header.Set("Authorization", "Bearer invalid-token")
	badAuthReq.Header.Set("X-User-Id", "U1001")
	badAuthRec := httptest.NewRecorder()
	h.ServeHTTP(badAuthRec, badAuthReq)
	assert.Equal(t, http.StatusUnauthorized, badAuthRec.Code)

	token, err := jwt.GenerateAccessToken("U1001", false)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "/messages?targetId=U1002&cursor=after_seq:0&pageSize=10", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))

	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "after_seq:1", body["nextCursor"])
	list, ok := body["list"].([]any)
	require.True(t, ok)
	require.Len(t, list, 1)
	first := list[0].(map[string]any)
	assert.Equal(t, "U1001", first["sendId"])
	assert.Equal(t, "hello http", first["content"])
}
