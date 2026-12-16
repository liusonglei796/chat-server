package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	userpb "chat_server/api/gen/user"
	"chat_server/app/group_service/internal/biz"
	"chat_server/app/group_service/internal/service"
	"chat_server/internal/infra/config"
	"chat_server/internal/infra/grpc_client"
	"chat_server/internal/infra/idempotency"
	"chat_server/internal/infra/jwt"
	"chat_server/pkg/enum/apply/apply_status"
	"chat_server/pkg/enum/group/add_mode"
	"chat_server/pkg/enum/group/group_status"
)

type stubUserServiceClient struct {
	userpb.UserServiceClient
	users []*userpb.PublicUserInfo
}

func (m *stubUserServiceClient) BatchGetPublicUserInfo(_ context.Context, _ *userpb.BatchGetPublicUserInfoRequest, _ ...grpc.CallOption) (*userpb.BatchGetPublicUserInfoResponse, error) {
	return &userpb.BatchGetPublicUserInfoResponse{Users: m.users}, nil
}

type stubGroupStore struct {
	biz.GroupStore
	ownedCalls int
}

func (s *stubGroupStore) FindByOwnerIdPaged(_ context.Context, ownerId string, _, _ int) ([]biz.GroupInfo, int64, error) {
	s.ownedCalls++
	return []biz.GroupInfo{
		{
			Uuid:    "G100",
			Name:    "Go Engineers",
			OwnerId: ownerId,
			Avatar:  "https://example.com/g.png",
		},
	}, 1, nil
}

func (s *stubGroupStore) FindByUuid(_ context.Context, uuid string) (*biz.GroupInfo, error) {
	return &biz.GroupInfo{
		Uuid:      uuid,
		Name:      "Go Engineers",
		OwnerId:   "U_ADMIN",
		AddMode:   add_mode.AUDIT,
		Status:    group_status.NORMAL,
		MemberCnt: 1,
	}, nil
}

func (s *stubGroupStore) IncrementMemberCountWithLimit(_ context.Context, _ string, _ int) (bool, error) {
	return true, nil
}

type stubGroupMemberStore struct {
	biz.GroupMemberStore
}

func (s *stubGroupMemberStore) FindByGroupAndUser(_ context.Context, groupUuid, userUuid string) (*biz.GroupMember, error) {
	if userUuid == "U_ADMIN" {
		return &biz.GroupMember{GroupUuid: groupUuid, UserUuid: userUuid, Role: 2}, nil
	}
	return nil, kerrors.NotFound("DB_NOT_FOUND", "not a member")
}

func (s *stubGroupMemberStore) CreateGroupMemberOrIgnore(_ context.Context, _ *biz.GroupMember) (bool, error) {
	return true, nil
}

type stubGroupApplyStore struct {
	biz.GroupApplyStore
	created int
	applies map[string]*biz.GroupApply
}

func (s *stubGroupApplyStore) FindByApplicantIdAndGroupId(_ context.Context, applicantId, groupId string) (*biz.GroupApply, error) {
	if a, ok := s.applies[applicantId+":"+groupId]; ok {
		cpy := *a
		return &cpy, nil
	}
	return nil, kerrors.NotFound("DB_NOT_FOUND", "not found")
}

func (s *stubGroupApplyStore) FindByGroupIdPendingPaged(_ context.Context, groupId string, _, _ int) ([]biz.GroupApply, int64, error) {
	var pending []biz.GroupApply
	for _, a := range s.applies {
		if a.GroupId == groupId && a.Status == apply_status.PENDING {
			pending = append(pending, *a)
		}
	}
	return pending, int64(len(pending)), nil
}

func (s *stubGroupApplyStore) CreateApply(_ context.Context, apply *biz.GroupApply) error {
	s.created++
	if s.applies == nil {
		s.applies = make(map[string]*biz.GroupApply)
	}
	cpy := *apply
	s.applies[apply.ApplicantId+":"+apply.GroupId] = &cpy
	return nil
}

func (s *stubGroupApplyStore) UpdateStatusIfPending(_ context.Context, uuid string, toStatus int8, expectedVersion int32) (bool, error) {
	for _, a := range s.applies {
		if a.Uuid == uuid && a.Status == apply_status.PENDING && a.Version == expectedVersion {
			a.Status = toStatus
			a.Version++
			return true, nil
		}
	}
	return false, nil
}

func TestGroupHTTPServer(t *testing.T) {
	const testSecret = "test-secret-key-1234567890123456"
	jwt.Init(testSecret, 60, 24)

	oldUserClient := grpc_client.UserClient
	grpc_client.UserClient = &stubUserServiceClient{
		users: []*userpb.PublicUserInfo{
			{Uuid: "U_NEW", Nickname: "NewUser", Avatar: "new.png"},
			{Uuid: "U_APP_PASS", Nickname: "Alice", Avatar: "a1.png"},
			{Uuid: "U_APP_REF", Nickname: "Bob", Avatar: "a2.png"},
			{Uuid: "U_APP_BLK", Nickname: "Charlie", Avatar: "a3.png"},
		},
	}
	defer func() {
		grpc_client.UserClient = oldUserClient
	}()

	store := &stubGroupStore{}
	applyStore := &stubGroupApplyStore{
		applies: map[string]*biz.GroupApply{
			"U_APP_PASS:G100": {Uuid: "A_PASS", ApplicantId: "U_APP_PASS", GroupId: "G100", Status: apply_status.PENDING, Message: "请通过", Version: 1},
			"U_APP_REF:G100":  {Uuid: "A_REF", ApplicantId: "U_APP_REF", GroupId: "G100", Status: apply_status.PENDING, Message: "", Version: 1},
			"U_APP_BLK:G100":  {Uuid: "A_BLK", ApplicantId: "U_APP_BLK", GroupId: "G100", Status: apply_status.PENDING, Message: "block me", Version: 1},
		},
	}
	uc := biz.NewGroupUsecase(nil, nil, store, &stubGroupMemberStore{}, applyStore, idempotency.NewMemoryStore())
	svc := service.NewGroupService(uc)
	srv := NewHTTPServer(
		svc,
		&config.Config{JWTConfig: config.JWTConfig{Secret: testSecret}},
	)

	t.Run("unauthenticated request returns 401 without CORS headers", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/groups/owned?page=1&pageSize=10", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		assert.Equal(t, http.StatusUnauthorized, rec.Code)
		assert.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))
	})

	t.Run("invalid Bearer JWT returns 401 even with X-User-Id", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/groups/owned?page=1&pageSize=10", nil)
		req.Header.Set("Authorization", "Bearer invalid-token")
		req.Header.Set("X-User-Id", "U100")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		assert.Equal(t, http.StatusUnauthorized, rec.Code)
		assert.Equal(t, 0, store.ownedCalls)
	})

	t.Run("valid Bearer JWT succeeds", func(t *testing.T) {
		token, err := jwt.GenerateAccessToken("U200", false)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodGet, "/groups/owned?page=1&pageSize=10", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		assert.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, 1, store.ownedCalls)
	})

	t.Run("authenticated GET /groups/owned returns default camelCase JSON without 1s debounce blocking", func(t *testing.T) {
		req1 := httptest.NewRequest(http.MethodGet, "/groups/owned?page=1&pageSize=10", nil)
		req1.Header.Set("X-User-Id", "U100")
		rec1 := httptest.NewRecorder()
		srv.ServeHTTP(rec1, req1)

		assert.Equal(t, http.StatusOK, rec1.Code)
		assert.Equal(t, 2, store.ownedCalls)
		assert.Empty(t, rec1.Header().Get("Access-Control-Allow-Origin"))

		var body map[string]any
		require.NoError(t, json.Unmarshal(rec1.Body.Bytes(), &body))
		list, ok := body["list"].([]any)
		require.True(t, ok)
		require.Len(t, list, 1)
		item := list[0].(map[string]any)
		assert.Equal(t, "G100", item["groupId"])
		assert.Equal(t, "Go Engineers", item["groupName"])

		req2 := httptest.NewRequest(http.MethodGet, "/groups/owned?page=1&pageSize=10", nil)
		req2.Header.Set("X-User-Id", "U100")
		rec2 := httptest.NewRecorder()
		srv.ServeHTTP(rec2, req2)

		assert.Equal(t, 3, store.ownedCalls)
		assert.Equal(t, http.StatusOK, rec2.Code)
	})

	t.Run("RESTful group apply HTTP routes enforce auth and return raw message", func(t *testing.T) {
		unauthCases := []struct {
			name   string
			method string
			path   string
			body   string
		}{
			{"apply", http.MethodPost, "/groups/applies", `{"group_id":"G100"}`},
			{"list", http.MethodGet, "/groups/applies?group_id=G100&page=1&pageSize=10", ""},
			{"approve", http.MethodPut, "/groups/applies/approve", `{"group_id":"G100","applicant_id":"U_APP_PASS"}`},
			{"refuse", http.MethodPut, "/groups/applies/refuse", `{"group_id":"G100","applicant_id":"U_APP_REF"}`},
			{"block", http.MethodPut, "/groups/applies/block", `{"group_id":"G100","applicant_id":"U_APP_BLK"}`},
		}
		for _, tc := range unauthCases {
			var req *http.Request
			if tc.body != "" {
				req = httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
				req.Header.Set("Content-Type", "application/json")
			} else {
				req = httptest.NewRequest(tc.method, tc.path, nil)
			}
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			assert.Equal(t, http.StatusUnauthorized, rec.Code, "unauthenticated %s should return 401", tc.name)
		}

		reqBadAuth := httptest.NewRequest(http.MethodPut, "/groups/applies/approve", bytes.NewBufferString(`{"group_id":"G100","applicant_id":"U_APP_PASS"}`))
		reqBadAuth.Header.Set("Content-Type", "application/json")
		reqBadAuth.Header.Set("Authorization", "Bearer invalid-token")
		reqBadAuth.Header.Set("X-User-Id", "U_ADMIN")
		recBadAuth := httptest.NewRecorder()
		srv.ServeHTTP(recBadAuth, reqBadAuth)
		assert.Equal(t, http.StatusUnauthorized, recBadAuth.Code)
		assert.Equal(t, int8(apply_status.PENDING), applyStore.applies["U_APP_PASS:G100"].Status)

		reqApply := httptest.NewRequest(http.MethodPost, "/groups/applies", bytes.NewBufferString(`{"group_id":"G100","message":"hi"}`))
		reqApply.Header.Set("Content-Type", "application/json")
		reqApply.Header.Set("X-User-Id", "U_NEW")
		recApply := httptest.NewRecorder()
		srv.ServeHTTP(recApply, reqApply)
		require.Equal(t, http.StatusOK, recApply.Code)
		assert.Equal(t, 1, applyStore.created)
		require.NotNil(t, applyStore.applies["U_NEW:G100"])
		assert.Equal(t, "G100", applyStore.applies["U_NEW:G100"].GroupId)
		assert.Equal(t, "hi", applyStore.applies["U_NEW:G100"].Message)

		reqList := httptest.NewRequest(http.MethodGet, "/groups/applies?groupId=G100&page=1&pageSize=10", nil)
		reqList.Header.Set("X-User-Id", "U_ADMIN")
		recList := httptest.NewRecorder()
		srv.ServeHTTP(recList, reqList)
		require.Equal(t, http.StatusOK, recList.Code)
		assert.NotContains(t, recList.Body.String(), "申请理由：")

		var listResp struct {
			Total int64 `json:"total,string"`
			List  []struct {
				ApplicantId     string `json:"applicantId"`
				ApplicantName   string `json:"applicantName"`
				ApplicantAvatar string `json:"applicantAvatar"`
				Message         string `json:"message"`
			} `json:"list"`
		}
		require.NoError(t, json.Unmarshal(recList.Body.Bytes(), &listResp))
		assert.Equal(t, int64(4), listResp.Total)
		require.Len(t, listResp.List, 4)
		msgs := make(map[string]string, len(listResp.List))
		for _, item := range listResp.List {
			msgs[item.ApplicantId] = item.Message
		}
		assert.Equal(t, "hi", msgs["U_NEW"])
		assert.Equal(t, "请通过", msgs["U_APP_PASS"])
		assert.Equal(t, "", msgs["U_APP_REF"])
		assert.Equal(t, "block me", msgs["U_APP_BLK"])

		reqApprove := httptest.NewRequest(http.MethodPut, "/groups/applies/approve", bytes.NewBufferString(`{"group_id":"G100","applicant_id":"U_APP_PASS"}`))
		reqApprove.Header.Set("Content-Type", "application/json")
		reqApprove.Header.Set("X-User-Id", "U_ADMIN")
		recApprove := httptest.NewRecorder()
		srv.ServeHTTP(recApprove, reqApprove)
		require.Equal(t, http.StatusOK, recApprove.Code)
		assert.Equal(t, int8(apply_status.AGREE), applyStore.applies["U_APP_PASS:G100"].Status)

		reqRefuse := httptest.NewRequest(http.MethodPut, "/groups/applies/refuse", bytes.NewBufferString(`{"group_id":"G100","applicant_id":"U_APP_REF"}`))
		reqRefuse.Header.Set("Content-Type", "application/json")
		reqRefuse.Header.Set("X-User-Id", "U_ADMIN")
		recRefuse := httptest.NewRecorder()
		srv.ServeHTTP(recRefuse, reqRefuse)
		require.Equal(t, http.StatusOK, recRefuse.Code)
		assert.Equal(t, int8(apply_status.REFUSE), applyStore.applies["U_APP_REF:G100"].Status)

		reqBlock := httptest.NewRequest(http.MethodPut, "/groups/applies/block", bytes.NewBufferString(`{"group_id":"G100","applicant_id":"U_APP_BLK"}`))
		reqBlock.Header.Set("Content-Type", "application/json")
		reqBlock.Header.Set("X-User-Id", "U_ADMIN")
		recBlock := httptest.NewRecorder()
		srv.ServeHTTP(recBlock, reqBlock)
		require.Equal(t, http.StatusOK, recBlock.Code)
		assert.Equal(t, int8(apply_status.BLOCKED), applyStore.applies["U_APP_BLK:G100"].Status)
	})

	t.Run("rejects identity spoofing on non-apply endpoints and ignores injected operator_id on apply endpoints", func(t *testing.T) {
		beforeOwnedCalls := store.ownedCalls

		reqOwnedSpoofHeader := httptest.NewRequest(http.MethodGet, "/groups/owned?user_id=U_ADMIN&page=1&pageSize=10", nil)
		reqOwnedSpoofHeader.Header.Set("X-User-Id", "U_ATTACKER_1")
		recOwnedSpoofHeader := httptest.NewRecorder()
		srv.ServeHTTP(recOwnedSpoofHeader, reqOwnedSpoofHeader)
		assert.Equal(t, http.StatusForbidden, recOwnedSpoofHeader.Code)
		assert.Equal(t, beforeOwnedCalls, store.ownedCalls)

		token, err := jwt.GenerateAccessToken("U_ATTACKER_2", false)
		require.NoError(t, err)
		reqOwnedSpoofJWT := httptest.NewRequest(http.MethodGet, "/groups/owned?user_id=U_ADMIN&page=1&pageSize=10", nil)
		reqOwnedSpoofJWT.Header.Set("Authorization", "Bearer "+token)
		recOwnedSpoofJWT := httptest.NewRecorder()
		srv.ServeHTTP(recOwnedSpoofJWT, reqOwnedSpoofJWT)
		assert.Equal(t, http.StatusForbidden, recOwnedSpoofJWT.Code)
		assert.Equal(t, beforeOwnedCalls, store.ownedCalls)

		reqOwnedUnauth := httptest.NewRequest(http.MethodGet, "/groups/owned?user_id=U_ADMIN&page=1&pageSize=10", nil)
		recOwnedUnauth := httptest.NewRecorder()
		srv.ServeHTTP(recOwnedUnauth, reqOwnedUnauth)
		assert.Equal(t, http.StatusUnauthorized, recOwnedUnauth.Code)
		assert.Equal(t, beforeOwnedCalls, store.ownedCalls)

		reqLeaveSpoof := httptest.NewRequest(http.MethodPost, "/groups/leave", bytes.NewBufferString(`{"user_id":"U_ADMIN","group_id":"G100"}`))
		reqLeaveSpoof.Header.Set("Content-Type", "application/json")
		reqLeaveSpoof.Header.Set("X-User-Id", "U_ATTACKER_1")
		recLeaveSpoof := httptest.NewRecorder()
		srv.ServeHTTP(recLeaveSpoof, reqLeaveSpoof)
		assert.Equal(t, http.StatusForbidden, recLeaveSpoof.Code)

		applyStore.applies["U_SPOOF_TARGET:G100"] = &biz.GroupApply{
			Uuid: "A_SPOOF", ApplicantId: "U_SPOOF_TARGET", GroupId: "G100", Status: apply_status.PENDING, Version: 1,
		}

		reqSpoofApply := httptest.NewRequest(http.MethodPut, "/groups/applies/approve", bytes.NewBufferString(`{"operator_id":"U_ADMIN","group_id":"G100","applicant_id":"U_SPOOF_TARGET"}`))
		reqSpoofApply.Header.Set("Content-Type", "application/json")
		reqSpoofApply.Header.Set("X-User-Id", "U_ATTACKER_1")
		recSpoofApply := httptest.NewRecorder()
		srv.ServeHTTP(recSpoofApply, reqSpoofApply)
		assert.Equal(t, http.StatusForbidden, recSpoofApply.Code)
		assert.Equal(t, int8(apply_status.PENDING), applyStore.applies["U_SPOOF_TARGET:G100"].Status)

		reqUnauthSpoofApply := httptest.NewRequest(http.MethodPut, "/groups/applies/approve", bytes.NewBufferString(`{"operator_id":"U_ADMIN","group_id":"G100","applicant_id":"U_SPOOF_TARGET"}`))
		reqUnauthSpoofApply.Header.Set("Content-Type", "application/json")
		recUnauthSpoofApply := httptest.NewRecorder()
		srv.ServeHTTP(recUnauthSpoofApply, reqUnauthSpoofApply)
		assert.Equal(t, http.StatusUnauthorized, recUnauthSpoofApply.Code)
		assert.Equal(t, int8(apply_status.PENDING), applyStore.applies["U_SPOOF_TARGET:G100"].Status)
	})
}
