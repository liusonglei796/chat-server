package biz

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"google.golang.org/grpc"

	friendshippb "chat_server/api/gen/friendship"
	messagepb "chat_server/api/gen/message"
	userpb "chat_server/api/gen/user"
	"chat_server/internal/infra/connroute"
	grpcinfra "chat_server/internal/infra/grpc_client"
	"chat_server/internal/infra/idempotency"
	"chat_server/pkg/constants"
	msgtype "chat_server/pkg/enum/message/message_type"
)

type mockRecallMessageStore struct {
	MessageStore
	msg          *Message
	updateOk     bool
	updateCalled int
}

func (m *mockRecallMessageStore) FindByUuid(_ context.Context, uuid string) (*Message, error) {
	if m.msg != nil && m.msg.Uuid == uuid {
		cpy := *m.msg
		return &cpy, nil
	}
	return nil, messagepb.ErrorMessageNotFound("消息不存在")
}

func (m *mockRecallMessageStore) UpdateContent(_ context.Context, uuid, content string, msgType int8) (bool, error) {
	m.updateCalled++
	if m.updateOk {
		m.msg.Content = content
		m.msg.Type = msgType
		return true, nil
	}
	return false, nil
}

type mockMsgStore struct {
	mu             sync.Mutex
	createdMsg     []*Message
	querySessionId string
	queryCursor    string
	dbMessages     []Message
	failCreate     bool
	failNextSeq    bool
	maxSeq         int64
	seqBySession   map[string]int64
	syncMessages   []Message
}

func (m *mockMsgStore) FindByUserIdsPaged(ctx context.Context, userOneId, userTwoId string, page, pageSize int) ([]Message, int64, error) {
	return nil, 0, nil
}
func (m *mockMsgStore) FindByUserIdsCursor(ctx context.Context, userOneId, userTwoId, cursor string, pageSize int) (*CursorPageMessageResult, error) {
	return nil, nil
}
func (m *mockMsgStore) FindByGroupIdPaged(ctx context.Context, groupId string, page, pageSize int) ([]Message, int64, error) {
	return nil, 0, nil
}
func (m *mockMsgStore) FindByGroupIdCursor(ctx context.Context, groupId, cursor string, pageSize int) (*CursorPageMessageResult, error) {
	return nil, nil
}
func (m *mockMsgStore) FindBySessionIdCursor(ctx context.Context, sessionId, cursor string, pageSize int) (*CursorPageMessageResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.querySessionId = sessionId
	m.queryCursor = cursor

	var cursorSeq int64
	if cursor != "" {
		cursorSeq, _ = strconv.ParseInt(cursor, 10, 64)
	}
	filtered := make([]Message, 0, len(m.dbMessages))
	for _, msg := range m.dbMessages {
		if cursorSeq > 0 && msg.SeqId >= cursorSeq {
			continue
		}
		filtered = append(filtered, msg)
	}
	hasMore := false
	nextCursor := ""
	if pageSize > 0 && len(filtered) > pageSize {
		filtered = filtered[:pageSize]
		hasMore = true
		nextCursor = ResolveNextCursor(filtered)
	}
	return &CursorPageMessageResult{
		Messages:   filtered,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}
func (m *mockMsgStore) FindBySessionIdSync(ctx context.Context, sessionId string, afterSeq int64, limit int) ([]Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.syncMessages, nil
}
func (m *mockMsgStore) GetMaxSeqBySessionId(ctx context.Context, sessionId string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.maxSeq, nil
}
func (m *mockMsgStore) NextSeq(ctx context.Context, sessionId string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failNextSeq {
		return 0, errors.New("next seq db error")
	}
	if m.seqBySession == nil {
		m.seqBySession = make(map[string]int64)
	}
	cur, ok := m.seqBySession[sessionId]
	if !ok {
		cur = m.maxSeq
	}
	cur++
	m.seqBySession[sessionId] = cur
	return cur, nil
}
func (m *mockMsgStore) FindByUuid(ctx context.Context, uuid string) (*Message, error) {
	return nil, nil
}
func (m *mockMsgStore) UpdateContent(ctx context.Context, uuid, content string, msgType int8) (bool, error) {
	return true, nil
}
func (m *mockMsgStore) Create(ctx context.Context, message *Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failCreate {
		return errors.New("db create error")
	}
	m.createdMsg = append(m.createdMsg, message)
	return nil
}

type mockSessStore struct {
	mu          sync.Mutex
	lastContent string
	sessions    map[string]*Session
}

func sessionKey(sendId, receiveId string) string {
	return sendId + ":" + receiveId
}

func (s *mockSessStore) FindByUuid(ctx context.Context, uuid string) (*Session, error) {
	return nil, nil
}
func (s *mockSessStore) FindBySendIdAndReceiveId(ctx context.Context, sendId, receiveId string) (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if session, ok := s.sessions[sessionKey(sendId, receiveId)]; ok {
		return session, nil
	}
	return nil, messagepb.ErrorSessionNotFound("会话不存在")
}
func (s *mockSessStore) FindBySendIdAndReceiveIdUnscoped(ctx context.Context, sendId, receiveId string) (*Session, error) {
	return s.FindBySendIdAndReceiveId(ctx, sendId, receiveId)
}
func (s *mockSessStore) FindBySendIdAndTypePaged(ctx context.Context, sendId string, receiveIdPrefix string, page, pageSize int) ([]Session, int64, error) {
	return nil, 0, nil
}
func (s *mockSessStore) FindBySendIdAndTypeCursor(ctx context.Context, sendId string, receiveIdPrefix, cursor string, pageSize int) (*CursorPageSessionResult, error) {
	return nil, nil
}
func (s *mockSessStore) CreateSession(ctx context.Context, session *Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions == nil {
		s.sessions = make(map[string]*Session)
	}
	key := sessionKey(session.SendId, session.ReceiveId)
	if existing, ok := s.sessions[key]; ok {
		session.Uuid = existing.Uuid
		return nil
	}
	s.sessions[key] = session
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
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.sessions[sessionKey(sendId, receiveId)]
	if !ok {
		return false, nil
	}
	session.LastMessage = content
	session.LastMessageType = msgType
	session.LastSeqId = seqId
	s.lastContent = content
	return true, nil
}

type fakeTimerEntry struct {
	delay time.Duration
	fn    func()
}

type fakeScheduler struct {
	mu      sync.Mutex
	entries []fakeTimerEntry
}

func (s *fakeScheduler) AfterFunc(d time.Duration, fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = append(s.entries, fakeTimerEntry{delay: d, fn: fn})
}

func (s *fakeScheduler) PendingCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}

func (s *fakeScheduler) FireNext() (time.Duration, bool) {
	s.mu.Lock()
	if len(s.entries) == 0 {
		s.mu.Unlock()
		return 0, false
	}
	entry := s.entries[0]
	s.entries = s.entries[1:]
	s.mu.Unlock()

	entry.fn()
	return entry.delay, true
}

func (s *fakeScheduler) DrainAll(maxSteps int) []time.Duration {
	var fired []time.Duration
	for i := 0; i < maxSteps; i++ {
		d, ok := s.FireNext()
		if !ok {
			break
		}
		fired = append(fired, d)
	}
	return fired
}

type mockRouteStore struct {
	mu            sync.Mutex
	routes        map[string]string
	evalFailCount map[string]int
}

var _ connroute.Store = (*mockRouteStore)(nil)

func newMockRouteStore() *mockRouteStore {
	return &mockRouteStore{
		routes:        make(map[string]string),
		evalFailCount: make(map[string]int),
	}
}

func (s *mockRouteStore) hasKey(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.routes[key]
	return ok
}

func (s *mockRouteStore) getVal(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.routes[key]
}

func (s *mockRouteStore) setVal(key, val string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes[key] = val
}

func (s *mockRouteStore) Get(_ context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.routes[key], nil
}

func (s *mockRouteStore) Set(_ context.Context, key, value string, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes[key] = value
	return nil
}

func (s *mockRouteStore) Expire(_ context.Context, _ string, _ time.Duration) error {
	return nil
}

func (s *mockRouteStore) Eval(_ context.Context, script string, keys []string, args ...any) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(keys) == 0 || len(args) == 0 {
		return int64(0), nil
	}
	key := keys[0]
	if rem := s.evalFailCount[key]; rem != 0 {
		if rem > 0 {
			s.evalFailCount[key] = rem - 1
		}
		return nil, errors.New("redis eval failed")
	}
	if strings.Contains(script, "UNLINK") {
		expected, _ := args[0].(string)
		if cur, ok := s.routes[key]; ok && cur == expected {
			delete(s.routes, key)
			return int64(1), nil
		}
		return int64(0), nil
	}
	return int64(0), nil
}

func (s *mockRouteStore) SubmitTask(action func()) {
	action()
}

func TestMessageUsecase_RecallMessage_Atomic(t *testing.T) {
	ctx := context.Background()

	t.Run("first recall succeeds and triggers notify", func(t *testing.T) {
		msgStore := &mockRecallMessageStore{
			msg: &Message{
				Uuid:      "M1001",
				SendId:    "U1",
				ReceiveId: "U2",
				Type:      int8(msgtype.Text),
				Content:   "hello",
			},
			updateOk: true,
		}
		msgStore.msg.CreatedAt = time.Now()

		uc := NewMessageUsecase(msgStore, nil, nil, nil)
		notifyCalled := false
		uc.SetPushRecallNotify(func(messageUuid, receiveId string) {
			notifyCalled = true
		})

		err := uc.RecallMessage(ctx, "U1", RecallMessageRequest{
			MessageUuid: "M1001",
		})
		if err != nil {
			t.Fatalf("expected nil error, got %v", err)
		}
		if !notifyCalled {
			t.Fatal("expected notify to be called")
		}
		if msgStore.updateCalled != 1 {
			t.Fatalf("expected updateCalled=1, got %d", msgStore.updateCalled)
		}
	})

	t.Run("concurrent duplicate recall fails and does not notify", func(t *testing.T) {
		msgStore := &mockRecallMessageStore{
			msg: &Message{
				Uuid:      "M1001",
				SendId:    "U1",
				ReceiveId: "U2",
				Type:      int8(msgtype.Text),
				Content:   "hello",
			},
			updateOk: false,
		}
		msgStore.msg.CreatedAt = time.Now()

		uc := NewMessageUsecase(msgStore, nil, nil, nil)
		notifyCalled := false
		uc.SetPushRecallNotify(func(messageUuid, receiveId string) {
			notifyCalled = true
		})

		err := uc.RecallMessage(ctx, "U1", RecallMessageRequest{
			MessageUuid: "M1001",
		})
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if !messagepb.IsMessageAlreadyRecalled(err) && !messagepb.IsInvalidParam(err) {
			t.Fatalf("expected MessageAlreadyRecalled/InvalidParam, got %v", err)
		}
		if notifyCalled {
			t.Fatal("expected notify NOT to be called on duplicate recall")
		}
	})

	t.Run("retry recall on already recalled message heals idempotently with nil error and no notify", func(t *testing.T) {
		msgStore := &mockRecallMessageStore{
			msg: &Message{
				Uuid:      "M1001",
				SendId:    "U1",
				ReceiveId: "U2",
				Type:      int8(msgtype.Recall),
				Content:   "",
			},
			updateOk: false,
		}
		msgStore.msg.CreatedAt = time.Now()

		uc := NewMessageUsecase(msgStore, nil, nil, nil)
		notifyCalled := false
		uc.SetPushRecallNotify(func(messageUuid, receiveId string) {
			notifyCalled = true
		})

		err := uc.RecallMessage(ctx, "U1", RecallMessageRequest{
			MessageUuid: "M1001",
		})
		if err != nil {
			t.Fatalf("expected nil error for idempotent healing, got %v", err)
		}
		if notifyCalled {
			t.Fatal("expected notify NOT to be called on idempotent healing")
		}
		if msgStore.updateCalled != 0 {
			t.Fatalf("expected updateCalled=0 when already recalled, got %d", msgStore.updateCalled)
		}
	})
}

func TestSendMessage_EmptyReceiver(t *testing.T) {
	msgStore := &mockMsgStore{}
	sessStore := &mockSessStore{}
	routeStore := newMockRouteStore()
	idempStore := idempotency.NewMemoryStore()
	uc := NewMessageUsecase(msgStore, sessStore, routeStore, idempStore)

	req := ChatMessageRequest{
		ClientMsgId: "msg-fail-empty-rcv",
		SendId:      "U1001",
		ReceiveId:   "",
		Content:     "hello",
		Type:        int8(msgtype.Text),
	}
	_, err := uc.SendMessage(context.Background(), req)
	if err == nil {
		t.Fatal("expected error for empty receiveId, got nil")
	}
	if !messagepb.IsInvalidParam(err) {
		t.Fatalf("expected InvalidParam (400), got %v", err)
	}
	rec, ok := idempStore.Get("U1001", "SendMessage", "msg-fail-empty-rcv")
	if !ok {
		t.Fatal("expected idempotency record to be persisted on validation failure")
	}
	if rec.Status != idempotency.StatusFail || rec.Retryable || rec.ErrorCode != http.StatusBadRequest {
		t.Fatalf("expected non-retryable 400 FAIL record, got status=%s retryable=%v code=%d", rec.Status, rec.Retryable, rec.ErrorCode)
	}

	_, err = uc.SendMessage(context.Background(), req)
	if err == nil {
		t.Fatal("expected replayed non-retryable failure error, got nil")
	}
	ke := kerrors.FromError(err)
	if ke.Code != http.StatusBadRequest || ke.Reason != "IDEMPOTENCY_FAILED" {
		t.Fatalf("expected 400 IDEMPOTENCY_FAILED replay, got code=%d reason=%s err=%v", ke.Code, ke.Reason, err)
	}
	if len(msgStore.createdMsg) != 0 {
		t.Fatalf("expected 0 messages created, got %d", len(msgStore.createdMsg))
	}
}

func TestSendMessage_DbCreateFailDeletesDedupKey(t *testing.T) {
	msgStore := &mockMsgStore{failCreate: true}
	sessStore := &mockSessStore{}
	routeStore := newMockRouteStore()
	idempStore := idempotency.NewMemoryStore()
	uc := NewMessageUsecase(msgStore, sessStore, routeStore, idempStore)

	req := ChatMessageRequest{
		ClientMsgId: "msg-fail-db",
		SendId:      "U1001",
		ReceiveId:   "U1002",
		Content:     "hello db fail",
		Type:        int8(msgtype.Text),
	}

	_, err := uc.SendMessage(context.Background(), req)
	if err == nil {
		t.Fatal("expected error on db create failure, got nil")
	}
	if !messagepb.IsServerBusy(err) {
		t.Fatalf("expected ServerBusy (503) on db create failure, got %v", err)
	}

	rec, ok := idempStore.Get("U1001", "SendMessage", "msg-fail-db")
	if !ok {
		t.Fatal("expected idempotency record on db create failure")
	}
	if rec.Status != idempotency.StatusFail || !rec.Retryable || rec.ErrorCode != http.StatusServiceUnavailable {
		t.Fatalf("expected retryable 503 FAIL record, got status=%s retryable=%v code=%d", rec.Status, rec.Retryable, rec.ErrorCode)
	}

	msgStore.failCreate = false
	rsp, err := uc.SendMessage(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error on retry: %v", err)
	}
	if rsp.MessageUuid == "" {
		t.Fatal("expected valid message uuid on retry, got empty")
	}
	if len(msgStore.createdMsg) != 1 {
		t.Fatalf("expected 1 message created on retry, got %d", len(msgStore.createdMsg))
	}
	rec, ok = idempStore.Get("U1001", "SendMessage", "msg-fail-db")
	if !ok || rec.Status != idempotency.StatusSuccess {
		t.Fatalf("expected SUCCESS record after retry, got ok=%v status=%v", ok, rec)
	}
}

func TestSendMessage_Idempotent(t *testing.T) {
	msgStore := &mockMsgStore{}
	sessStore := &mockSessStore{}
	routeStore := newMockRouteStore()
	idempStore := idempotency.NewMemoryStore()
	uc := NewMessageUsecase(msgStore, sessStore, routeStore, idempStore)

	cachedRsp := SendMessageRespond{
		MessageUuid: "client-msg-123",
		CreatedAt:   "2026-10-10 12:00:00",
	}
	data, _ := json.Marshal(cachedRsp)
	idempStore.Seed(&idempotency.Record{
		UserID:         "U1001",
		Operation:      "SendMessage",
		IdempotencyKey: "client-msg-123",
		Status:         idempotency.StatusSuccess,
		Response:       data,
	})

	req := ChatMessageRequest{
		ClientMsgId: "client-msg-123",
		SendId:      "U1001",
		ReceiveId:   "U1002",
		Content:     "repeat message",
		Type:        int8(msgtype.Text),
	}

	rsp, err := uc.SendMessage(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error on idempotent call: %v", err)
	}
	if rsp.MessageUuid != "client-msg-123" {
		t.Fatalf("expected message uuid %s, got %s", "client-msg-123", rsp.MessageUuid)
	}
	if rsp.CreatedAt != "2026-10-10 12:00:00" {
		t.Fatalf("expected created_at %s, got %s", "2026-10-10 12:00:00", rsp.CreatedAt)
	}
	if len(msgStore.createdMsg) != 0 {
		t.Fatalf("expected 0 messages created on duplicate, got %d", len(msgStore.createdMsg))
	}
}

func TestSendMessage_InProgress_ReturnsTooManyRequests(t *testing.T) {
	msgStore := &mockMsgStore{}
	sessStore := &mockSessStore{}
	routeStore := newMockRouteStore()
	idempStore := idempotency.NewMemoryStore()
	uc := NewMessageUsecase(msgStore, sessStore, routeStore, idempStore)

	idempStore.Seed(&idempotency.Record{
		UserID:         "U1001",
		Operation:      "SendMessage",
		IdempotencyKey: "client-msg-in-prog",
		Status:         idempotency.StatusProcessing,
	})

	req := ChatMessageRequest{
		ClientMsgId: "client-msg-in-prog",
		SendId:      "U1001",
		ReceiveId:   "U1002",
		Content:     "concurrent message",
		Type:        int8(msgtype.Text),
	}

	_, err := uc.SendMessage(context.Background(), req)
	if err == nil {
		t.Fatal("expected error on IN_PROGRESS request, got nil")
	}
	ke := kerrors.FromError(err)
	if ke.Code != http.StatusTooManyRequests || ke.Reason != "IDEMPOTENCY_PROCESSING" {
		t.Fatalf("expected 429 IDEMPOTENCY_PROCESSING, got code=%d reason=%s err=%v", ke.Code, ke.Reason, err)
	}
	if len(msgStore.createdMsg) != 0 {
		t.Fatalf("expected 0 messages created while in progress, got %d", len(msgStore.createdMsg))
	}
}

func TestSendMessage_SuccessReplayAndCachedResponse(t *testing.T) {
	msgStore := &mockMsgStore{}
	sessStore := &mockSessStore{}
	routeStore := newMockRouteStore()
	idempStore := idempotency.NewMemoryStore()
	uc := NewMessageUsecase(msgStore, sessStore, routeStore, idempStore)

	clientMsgId := "client-msg-replay-1"
	req := ChatMessageRequest{
		ClientMsgId: clientMsgId,
		SendId:      "U1001",
		ReceiveId:   "U1002",
		Content:     "hello replay",
		Type:        int8(msgtype.Text),
	}

	rsp1, err := uc.SendMessage(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error on first send: %v", err)
	}
	if rsp1.MessageUuid == "" {
		t.Fatal("expected non-empty message uuid")
	}
	if len(msgStore.createdMsg) != 1 {
		t.Fatalf("expected 1 created message, got %d", len(msgStore.createdMsg))
	}

	rec, ok := idempStore.Get("U1001", "SendMessage", clientMsgId)
	if !ok || rec.Status != idempotency.StatusSuccess {
		t.Fatalf("expected persisted SUCCESS record, got ok=%v rec=%v", ok, rec)
	}

	rsp2, err := uc.SendMessage(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error on replay send: %v", err)
	}
	if rsp2.MessageUuid != rsp1.MessageUuid {
		t.Fatalf("expected replayed message uuid %s, got %s", rsp1.MessageUuid, rsp2.MessageUuid)
	}
	if rsp2.SeqId != rsp1.SeqId {
		t.Fatalf("expected replayed seq_id %d, got %d", rsp1.SeqId, rsp2.SeqId)
	}
	if rsp2.CreatedAt != rsp1.CreatedAt {
		t.Fatalf("expected replayed created_at %s, got %s", rsp1.CreatedAt, rsp2.CreatedAt)
	}
	if len(msgStore.createdMsg) != 1 {
		t.Fatalf("expected still 1 created message on replay, got %d", len(msgStore.createdMsg))
	}
}

func TestSendMessage_RejectsRemovedAudioVideoTypes(t *testing.T) {
	for _, typ := range []int8{1, 3} {
		t.Run(fmt.Sprintf("type_%d", typ), func(t *testing.T) {
			uc := NewMessageUsecase(&mockMsgStore{}, &mockSessStore{}, newMockRouteStore(), nil)

			_, err := uc.SendMessage(context.Background(), ChatMessageRequest{
				ClientMsgId: fmt.Sprintf("removed-type-%d", typ),
				SendId:      "U1001",
				ReceiveId:   "U1002",
				Content:     "should be rejected",
				Type:        typ,
			})
			if err == nil {
				t.Fatalf("expected type %d to be rejected", typ)
			}
		})
	}
}

func TestSendMessage_UpdatesSessionLastMessageSynchronously(t *testing.T) {
	msgStore := &mockMsgStore{}
	sessStore := &mockSessStore{}
	uc := NewMessageUsecase(msgStore, sessStore, newMockRouteStore(), nil)

	req := ChatMessageRequest{
		ClientMsgId: "client-msg-sync-session",
		SendId:      "U1001",
		ReceiveId:   "U1002",
		Content:     "sync session update",
		Type:        int8(msgtype.Text),
	}
	if _, err := uc.SendMessage(context.Background(), req); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	sessStore.mu.Lock()
	got := sessStore.lastContent
	sessStore.mu.Unlock()
	if got != req.Content {
		t.Fatalf("expected session last message %q right after SendMessage, got %q", req.Content, got)
	}
}

func TestSendMessage_CreatesRecipientSessionOnFirstDirectMessage(t *testing.T) {
	msgStore := &mockMsgStore{}
	sessStore := &mockSessStore{}
	uc := NewMessageUsecase(msgStore, sessStore, newMockRouteStore(), nil)

	req := ChatMessageRequest{
		ClientMsgId: "client-msg-first-direct",
		SendId:      "U1001",
		ReceiveId:   "U1002",
		Content:     "first direct message",
		Type:        int8(msgtype.Text),
	}
	if _, err := uc.SendMessage(context.Background(), req); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	sessStore.mu.Lock()
	defer sessStore.mu.Unlock()
	if _, ok := sessStore.sessions[sessionKey("U1001", "U1002")]; !ok {
		t.Fatal("expected sender session to exist")
	}
	recipient, ok := sessStore.sessions[sessionKey("U1002", "U1001")]
	if !ok {
		t.Fatal("expected recipient session to be created on first direct message")
	}
	if recipient.LastMessage != req.Content {
		t.Fatalf("expected recipient last message %q, got %q", req.Content, recipient.LastMessage)
	}
}

func TestSendMessage_AssignsMonotonicSeqFromStore(t *testing.T) {
	t.Run("monotonic seq from MessageStore.NextSeq with nil routeStore", func(t *testing.T) {
		msgStore := &mockMsgStore{maxSeq: 50}
		sessStore := &mockSessStore{}
		uc := NewMessageUsecase(msgStore, sessStore, nil, nil)

		rsp1, err := uc.SendMessage(context.Background(), ChatMessageRequest{
			SendId:    "U1001",
			ReceiveId: "U1002",
			Content:   "first",
			Type:      int8(msgtype.Text),
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rsp1.SeqId != 51 {
			t.Fatalf("expected seq 51, got %d", rsp1.SeqId)
		}

		rsp2, err := uc.SendMessage(context.Background(), ChatMessageRequest{
			SendId:    "U1002",
			ReceiveId: "U1001",
			Content:   "second",
			Type:      int8(msgtype.Text),
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rsp2.SeqId != 52 {
			t.Fatalf("expected seq 52, got %d", rsp2.SeqId)
		}
	})

	t.Run("propagates NextSeq failure as ServerBusy", func(t *testing.T) {
		msgStore := &mockMsgStore{failNextSeq: true}
		uc := NewMessageUsecase(msgStore, &mockSessStore{}, nil, nil)

		_, err := uc.SendMessage(context.Background(), ChatMessageRequest{
			SendId:    "U1001",
			ReceiveId: "U1002",
			Content:   "will fail",
			Type:      int8(msgtype.Text),
		})
		if !messagepb.IsServerBusy(err) {
			t.Fatalf("expected ServerBusy on NextSeq error, got %v", err)
		}
		if len(msgStore.createdMsg) != 0 {
			t.Fatalf("expected 0 messages created when NextSeq fails, got %d", len(msgStore.createdMsg))
		}
	})
}

func TestResolveConnectorTargets_GroupsByConnector(t *testing.T) {
	t.Run("aggregates online users by connector addr", func(t *testing.T) {
		routeStore := newMockRouteStore()
		routeStore.setVal(constants.CacheKeyUserConn+"U1", "connector-1:8001")
		routeStore.setVal(constants.CacheKeyUserConn+"U2", "connector-1:8001")
		routeStore.setVal(constants.CacheKeyUserConn+"U3", "connector-2:8001")

		uc := NewMessageUsecase(nil, nil, routeStore, nil)
		got := uc.resolveConnectorTargets(context.Background(), []string{"U1", "U2", "U3", "U4"})

		if len(got["connector-1:8001"]) != 2 {
			t.Fatalf("expected 2 users on connector-1, got %v", got["connector-1:8001"])
		}
		if len(got["connector-2:8001"]) != 1 || got["connector-2:8001"][0] != "U3" {
			t.Fatalf("expected U3 on connector-2, got %v", got["connector-2:8001"])
		}
	})

	t.Run("returns empty targets when routeStore is nil", func(t *testing.T) {
		uc := NewMessageUsecase(nil, nil, nil, nil)
		got := uc.resolveConnectorTargets(context.Background(), []string{"U1", "U2"})
		if len(got) != 0 {
			t.Fatalf("expected empty targets when connRouter is disabled, got %v", got)
		}
	})
}

func TestResolveSessionId(t *testing.T) {
	sid1 := ResolveSessionId("U1001", "U1002")
	sid2 := ResolveSessionId("U1002", "U1001")
	if sid1 != "P_U1001_U1002" {
		t.Fatalf("expected P_U1001_U1002, got %s", sid1)
	}
	if sid1 != sid2 {
		t.Fatalf("expected bidirectional consistency: %s != %s", sid1, sid2)
	}

	groupSid := ResolveSessionId("U1001", "G2001")
	if groupSid != "G2001" {
		t.Fatalf("expected G2001, got %s", groupSid)
	}
}

func TestSeqIdCursorPagination(t *testing.T) {
	sessionId := "P_U1001_U1002"
	msg2 := Message{
		Uuid:      "M1000000000000000002",
		SessionId: sessionId,
		SeqId:     102,
		SendId:    "U1002",
		ReceiveId: "U1001",
		Content:   "msg 2",
		Type:      int8(msgtype.Text),
		CreatedAt: time.Now(),
	}
	msg1 := Message{
		Uuid:      "M1000000000000000001",
		SessionId: sessionId,
		SeqId:     101,
		SendId:    "U1001",
		ReceiveId: "U1002",
		Content:   "msg 1",
		Type:      int8(msgtype.Text),
		CreatedAt: time.Now().Add(-1 * time.Minute),
	}
	msgStore := &mockMsgStore{
		dbMessages: []Message{msg2, msg1},
	}
	uc := NewMessageUsecase(msgStore, &mockSessStore{}, nil, nil)

	list, _, hasMore, err := uc.getMessagesBySessionIdCursor(context.Background(), sessionId, "", 10)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(list) != 2 || hasMore {
		t.Fatalf("expected 2 messages with hasMore=false, got len=%d hasMore=%v", len(list), hasMore)
	}
	if msgStore.querySessionId != sessionId {
		t.Fatalf("expected DB queried for %s, got %s", sessionId, msgStore.querySessionId)
	}

	list2, _, _, err := uc.getMessagesBySessionIdCursor(context.Background(), sessionId, "102", 10)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if msgStore.queryCursor != "102" {
		t.Fatalf("expected cursor '102' forwarded to store, got %q", msgStore.queryCursor)
	}
	if len(list2) != 1 || list2[0].SeqId != 101 {
		t.Fatalf("expected msg1 with seq_id 101, got %+v", list2)
	}
}

func TestBuildMessageFromRequest_SessionId(t *testing.T) {
	uc := NewMessageUsecase(&mockMsgStore{}, &mockSessStore{}, nil, nil)

	req := ChatMessageRequest{
		SendId:    "U1002",
		ReceiveId: "U1001",
		Content:   "test",
		Type:      int8(msgtype.Text),
	}
	msg, err := uc.buildMessageFromRequest(req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if msg.SessionId != "P_U1001_U1002" {
		t.Fatalf("expected SessionId P_U1001_U1002, got %s", msg.SessionId)
	}

	reqGroup := ChatMessageRequest{
		SendId:    "U1002",
		ReceiveId: "G3001",
		Content:   "test group",
		Type:      int8(msgtype.Text),
	}
	msgGroup, err := uc.buildMessageFromRequest(reqGroup)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if msgGroup.SessionId != "G3001" {
		t.Fatalf("expected SessionId G3001, got %s", msgGroup.SessionId)
	}

	reqMismatch := ChatMessageRequest{
		SessionId: "P_U1001_U9999",
		SendId:    "U1002",
		ReceiveId: "U1001",
		Content:   "cross session",
		Type:      int8(msgtype.Text),
	}
	if _, err := uc.buildMessageFromRequest(reqMismatch); err == nil {
		t.Fatal("expected error for mismatched session id")
	}

	reqSessionUuid := ChatMessageRequest{
		SessionId: "S123456",
		SendId:    "U1002",
		ReceiveId: "U1001",
		Content:   "session uuid",
		Type:      int8(msgtype.Text),
	}
	msgSessionUuid, err := uc.buildMessageFromRequest(reqSessionUuid)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if msgSessionUuid.SessionId != "P_U1001_U1002" {
		t.Fatalf("expected resolved SessionId P_U1001_U1002, got %s", msgSessionUuid.SessionId)
	}
}

func TestSyncMessages(t *testing.T) {
	msgStore := &mockMsgStore{
		syncMessages: []Message{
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
	uc := NewMessageUsecase(msgStore, &mockSessStore{}, nil, nil)

	_, err := uc.SyncMessages(context.Background(), "U9999", "P_U1001_U1002", 0, 10)
	if err == nil {
		t.Fatal("expected forbidden error for non-participant")
	}

	res, err := uc.SyncMessages(context.Background(), "U1001", "P_U1001_U1002", 0, 10)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(res))
	}
	if res[0].SeqId != 1 || res[1].SeqId != 2 {
		t.Fatalf("expected seq 1 and 2, got %d and %d", res[0].SeqId, res[1].SeqId)
	}
}

type mockFriendshipClient struct {
	friendshippb.FriendshipServiceClient
	status int32
	err    error
}

func (m *mockFriendshipClient) CheckFriendship(ctx context.Context, in *friendshippb.CheckFriendshipRequest, opts ...grpc.CallOption) (*friendshippb.CheckFriendshipResponse, error) {
	if m.err != nil {
		return nil, m.err
	}
	return &friendshippb.CheckFriendshipResponse{Status: m.status}, nil
}

type mockUserClient struct {
	userpb.UserServiceClient
	status int32
	err    error
}

func (m *mockUserClient) GetUserStatus(ctx context.Context, in *userpb.GetUserStatusRequest, opts ...grpc.CallOption) (*userpb.GetUserStatusResponse, error) {
	if m.err != nil {
		return nil, m.err
	}
	return &userpb.GetUserStatusResponse{Status: m.status}, nil
}

func (m *mockUserClient) BatchGetPublicUserInfo(ctx context.Context, in *userpb.BatchGetPublicUserInfoRequest, opts ...grpc.CallOption) (*userpb.BatchGetPublicUserInfoResponse, error) {
	if m.err != nil {
		return nil, m.err
	}
	return &userpb.BatchGetPublicUserInfoResponse{}, nil
}

func TestMain(m *testing.M) {
	oldUserClient := grpcinfra.UserClient
	oldFriendshipClient := grpcinfra.FriendshipClient
	grpcinfra.UserClient = &mockUserClient{status: 0}
	grpcinfra.FriendshipClient = &mockFriendshipClient{status: 1}
	code := m.Run()
	grpcinfra.UserClient = oldUserClient
	grpcinfra.FriendshipClient = oldFriendshipClient
	os.Exit(code)
}

func TestCheckSendPermission_FriendshipStatuses(t *testing.T) {
	uc := NewMessageUsecase(&mockMsgStore{}, &mockSessStore{}, nil, nil)
	ctx := context.Background()

	oldClient := grpcinfra.FriendshipClient
	defer func() {
		grpcinfra.FriendshipClient = oldClient
	}()

	tests := []struct {
		name          string
		status        int32
		expectedError string
	}{
		{
			name:          "Status 0 - 非好友，拦截并提示添加好友",
			status:        0,
			expectedError: "你们不是好友，请先添加好友",
		},
		{
			name:          "Status 1 - 正常好友，鉴权通过放行",
			status:        1,
			expectedError: "",
		},
		{
			name:          "Status 2 - 我拉黑了对方，微信同款单向特权放行发送",
			status:        2,
			expectedError: "",
		},
		{
			name:          "Status 3 - 被对方拉黑，拦截并提示拒收",
			status:        3,
			expectedError: "消息已发出，但被对方拒收了",
		},
		{
			name:          "Status 4 - 被对方单向删除（僵尸粉），拦截并提示朋友验证",
			status:        4,
			expectedError: "开启了朋友验证，你还不是他（她）朋友",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			grpcinfra.FriendshipClient = &mockFriendshipClient{status: tt.status}
			err := uc.checkSendPermission(ctx, "U1001", "U1002")
			if tt.expectedError == "" {
				if err != nil {
					t.Fatalf("expected nil error for status %d, got: %v", tt.status, err)
				}
			} else {
				if err == nil {
					t.Fatalf("expected error for status %d, got nil", tt.status)
				}
				if !strings.Contains(err.Error(), tt.expectedError) {
					t.Fatalf("expected error containing %q, got: %v", tt.expectedError, err)
				}
			}
		})
	}
}

func TestCheckSendPermission_DependencyErrorFailsClosed(t *testing.T) {
	uc := NewMessageUsecase(&mockMsgStore{}, &mockSessStore{}, nil, nil)
	ctx := context.Background()

	t.Run("user service error", func(t *testing.T) {
		old := grpcinfra.UserClient
		t.Cleanup(func() { grpcinfra.UserClient = old })
		grpcinfra.UserClient = &mockUserClient{err: errors.New("user service unavailable")}

		err := uc.checkSendPermission(ctx, "U1001", "U1002")
		if err == nil {
			t.Fatal("expected error when user service is unavailable")
		}
		if !messagepb.IsServerBusy(err) && !kerrors.IsServiceUnavailable(err) {
			t.Fatalf("expected ServerBusy, got %v", err)
		}
	})

	t.Run("friendship service error", func(t *testing.T) {
		old := grpcinfra.FriendshipClient
		t.Cleanup(func() { grpcinfra.FriendshipClient = old })
		grpcinfra.FriendshipClient = &mockFriendshipClient{err: errors.New("friendship service unavailable")}

		err := uc.checkSendPermission(ctx, "U1001", "U1002")
		if err == nil {
			t.Fatal("expected error when friendship service is unavailable")
		}
		if !messagepb.IsServerBusy(err) && !kerrors.IsServiceUnavailable(err) {
			t.Fatalf("expected ServerBusy, got %v", err)
		}
	})
}

func TestTrySendBack_CASRouteCleanupDoesNotClobberNewRoute(t *testing.T) {
	ctx := context.Background()
	routeKey := connroute.Key("U1")

	t.Run("no-op when connRouter is disabled (nil routeStore)", func(t *testing.T) {
		uc := NewMessageUsecase(&mockMsgStore{}, &mockSessStore{}, nil, nil)
		pushed := false
		uc.pushToConnector = func(_ context.Context, _, _, _ string, _ []byte) error {
			pushed = true
			return nil
		}
		uc.trySendBack(ctx, "U1", "M1", []byte(`{"ok":true}`))
		if pushed {
			t.Fatal("expected pushToConnector not to be called when connRouter is disabled")
		}
	})

	t.Run("deletes stale route when value still equals failed connector", func(t *testing.T) {
		routeStore := newMockRouteStore()
		sched := &fakeScheduler{}
		routeStore.setVal(routeKey, "connector-old:8001")

		uc := NewMessageUsecase(&mockMsgStore{}, &mockSessStore{}, routeStore, nil)
		uc.connRouter = connroute.New(routeStore, connroute.WithAfterFunc(sched.AfterFunc))
		uc.pushToConnector = func(_ context.Context, connAddr, targetUserId, messageUuid string, payload []byte) error {
			return errors.New("connector unreachable")
		}

		uc.trySendBack(ctx, "U1", "M1", []byte(`{"ok":true}`))

		if routeStore.hasKey(routeKey) {
			t.Fatalf("expected stale route %q to be deleted, still got %q", "connector-old:8001", routeStore.getVal(routeKey))
		}
		if sched.PendingCount() != 0 {
			t.Fatalf("expected no pending retry timers, got %d", sched.PendingCount())
		}
	})

	t.Run("preserves newly registered route when user reconnects mid-push", func(t *testing.T) {
		routeStore := newMockRouteStore()
		sched := &fakeScheduler{}
		routeStore.setVal(routeKey, "connector-old:8001")

		uc := NewMessageUsecase(&mockMsgStore{}, &mockSessStore{}, routeStore, nil)
		uc.connRouter = connroute.New(routeStore, connroute.WithAfterFunc(sched.AfterFunc))
		uc.pushToConnector = func(_ context.Context, connAddr, targetUserId, messageUuid string, payload []byte) error {
			routeStore.setVal(routeKey, "connector-new:8002")
			return errors.New("user offline on old connector")
		}

		uc.trySendBack(ctx, "U1", "M1", []byte(`{"ok":true}`))

		if got := routeStore.getVal(routeKey); got != "connector-new:8002" {
			t.Fatalf("expected new route connector-new:8002 to be preserved, got %q", got)
		}
		if sched.PendingCount() != 0 {
			t.Fatalf("expected no retries when CAS returned 0 (value changed), got %d", sched.PendingCount())
		}
	})

	t.Run("retries CAS on transient redis eval error without clobbering new route", func(t *testing.T) {
		routeStore := newMockRouteStore()
		sched := &fakeScheduler{}
		routeStore.setVal(routeKey, "connector-old:8001")
		routeStore.mu.Lock()
		routeStore.evalFailCount[routeKey] = 1
		routeStore.mu.Unlock()

		uc := NewMessageUsecase(&mockMsgStore{}, &mockSessStore{}, routeStore, nil)
		uc.connRouter = connroute.New(routeStore,
			connroute.WithAfterFunc(sched.AfterFunc),
			connroute.WithUnbindRetry(3, 50*time.Millisecond, time.Second),
		)
		uc.pushToConnector = func(_ context.Context, connAddr, targetUserId, messageUuid string, payload []byte) error {
			routeStore.setVal(routeKey, "connector-new:8002")
			return errors.New("push failed")
		}

		uc.trySendBack(ctx, "U1", "M1", []byte(`{"ok":true}`))

		delays := sched.DrainAll(5)
		if len(delays) != 1 || delays[0] != 50*time.Millisecond {
			t.Fatalf("expected 1 retry at 50ms after transient eval error, got %v", delays)
		}
		if got := routeStore.getVal(routeKey); got != "connector-new:8002" {
			t.Fatalf("expected new route preserved after retry, got %q", got)
		}
	})
}

func TestGroupFanout_CASRouteCleanupDoesNotClobberNewRoute(t *testing.T) {
	ctx := context.Background()

	t.Run("partial failedUserIds deletes only stale route and preserves reconnected user", func(t *testing.T) {
		routeStore := newMockRouteStore()
		sched := &fakeScheduler{}
		routeStore.setVal(connroute.Key("U1"), "connector-old:8001")
		routeStore.setVal(connroute.Key("U2"), "connector-old:8001")

		fanout := NewGroupFanout(routeStore)
		fanout.connRouter = connroute.New(routeStore, connroute.WithAfterFunc(sched.AfterFunc))
		fanout.pushToConnectorUsers = func(_ context.Context, connAddr string, targetUserIds []string, messageUuid string, payload []byte) ([]string, error) {
			routeStore.setVal(connroute.Key("U1"), "connector-new:8002")
			return []string{"U1", "U2"}, nil
		}

		err := fanout.Execute(ctx, &GroupFanoutTask{
			GroupId:     "G1",
			MessageUuid: "M1",
			MemberIds:   []string{"U1", "U2"},
			Payload:     json.RawMessage(`{"content":"hi"}`),
		})
		if err != nil {
			t.Fatalf("Execute returned error: %v", err)
		}

		if got := routeStore.getVal(connroute.Key("U1")); got != "connector-new:8002" {
			t.Fatalf("expected U1 new route preserved, got %q", got)
		}
		if routeStore.hasKey(connroute.Key("U2")) {
			t.Fatalf("expected U2 stale route deleted, got %q", routeStore.getVal(connroute.Key("U2")))
		}
		if sched.PendingCount() != 0 {
			t.Fatalf("expected 0 pending timers, got %d", sched.PendingCount())
		}
	})

	t.Run("batch push error cleans stale routes with CAS without clobbering reconnected user", func(t *testing.T) {
		routeStore := newMockRouteStore()
		sched := &fakeScheduler{}
		routeStore.setVal(connroute.Key("U1"), "connector-old:8001")
		routeStore.setVal(connroute.Key("U2"), "connector-old:8001")

		fanout := NewGroupFanout(routeStore)
		fanout.connRouter = connroute.New(routeStore, connroute.WithAfterFunc(sched.AfterFunc))
		fanout.pushToConnectorUsers = func(_ context.Context, connAddr string, targetUserIds []string, messageUuid string, payload []byte) ([]string, error) {
			routeStore.setVal(connroute.Key("U1"), "connector-new:8002")
			return nil, errors.New("connector unavailable")
		}

		err := fanout.Execute(ctx, &GroupFanoutTask{
			GroupId:     "G1",
			MessageUuid: "M2",
			MemberIds:   []string{"U1", "U2"},
			Payload:     json.RawMessage(`{"content":"hi"}`),
		})
		if err != nil {
			t.Fatalf("Execute returned error: %v", err)
		}

		if got := routeStore.getVal(connroute.Key("U1")); got != "connector-new:8002" {
			t.Fatalf("expected U1 new route preserved on batch error, got %q", got)
		}
		if routeStore.hasKey(connroute.Key("U2")) {
			t.Fatalf("expected U2 stale route deleted on batch error, got %q", routeStore.getVal(connroute.Key("U2")))
		}
		if sched.PendingCount() != 0 {
			t.Fatalf("expected 0 pending timers, got %d", sched.PendingCount())
		}
	})
}
