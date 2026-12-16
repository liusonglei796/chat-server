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
	"chat_server/app/friendship_service/internal/biz"
	"chat_server/app/friendship_service/internal/service"
	"chat_server/internal/infra/config"
	"chat_server/internal/infra/grpc_client"
	"chat_server/internal/infra/jwt"
	"chat_server/pkg/enum/apply/apply_status"
)

func init() {
	jwt.Init("test-secret-key-1234567890123456", 60, 24)
}

type stubFriendshipStore struct {
	biz.Store
	remarkCalls int
}

func (s *stubFriendshipStore) FindFriendsByUserId(_ context.Context, _ string, _, _ int) ([]biz.Friendship, int64, error) {
	return nil, 0, nil
}

func (s *stubFriendshipStore) IsFriend(_ context.Context, _, _ string) (bool, error) {
	return true, nil
}

func (s *stubFriendshipStore) FindByUserIdAndFriendId(_ context.Context, _, _ string) (*biz.Friendship, error) {
	return nil, kerrors.NotFound("DB_NOT_FOUND", "not found")
}

func (s *stubFriendshipStore) UpsertFriendship(_ context.Context, _ *biz.Friendship) error {
	return nil
}

func (s *stubFriendshipStore) UpdateRemark(_ context.Context, _, _, _ string) error {
	s.remarkCalls++
	return nil
}

type stubFriendApplyStore struct {
	biz.FriendApplyStore
	created int
	applies map[string]*biz.FriendApply
}

func (s *stubFriendApplyStore) FindByApplicantIdAndFriendId(_ context.Context, applicantId, friendId string) (*biz.FriendApply, error) {
	if a, ok := s.applies[applicantId+":"+friendId]; ok {
		cpy := *a
		return &cpy, nil
	}
	return nil, kerrors.NotFound("DB_NOT_FOUND", "not found")
}

func (s *stubFriendApplyStore) FindByFriendIdPendingPaged(_ context.Context, friendId string, _, _ int) ([]biz.FriendApply, int64, error) {
	var pending []biz.FriendApply
	for _, a := range s.applies {
		if a.FriendId == friendId && a.Status == apply_status.PENDING {
			pending = append(pending, *a)
		}
	}
	return pending, int64(len(pending)), nil
}

func (s *stubFriendApplyStore) CreateApply(_ context.Context, apply *biz.FriendApply) error {
	s.created++
	if s.applies == nil {
		s.applies = make(map[string]*biz.FriendApply)
	}
	cpy := *apply
	s.applies[apply.ApplicantId+":"+apply.FriendId] = &cpy
	return nil
}

func (s *stubFriendApplyStore) UpdateStatusIfPending(_ context.Context, uuid string, toStatus int8, expectedVersion int32) (bool, error) {
	for _, a := range s.applies {
		if a.Uuid == uuid && a.Status == apply_status.PENDING && a.Version == expectedVersion {
			a.Status = toStatus
			a.Version++
			return true, nil
		}
	}
	return false, nil
}

type stubUserServiceClient struct {
	userpb.UserServiceClient
}

func (s *stubUserServiceClient) GetUserStatus(_ context.Context, _ *userpb.GetUserStatusRequest, _ ...grpc.CallOption) (*userpb.GetUserStatusResponse, error) {
	return &userpb.GetUserStatusResponse{Status: 0}, nil
}

func (s *stubUserServiceClient) BatchGetPublicUserInfo(_ context.Context, req *userpb.BatchGetPublicUserInfoRequest, _ ...grpc.CallOption) (*userpb.BatchGetPublicUserInfoResponse, error) {
	users := make([]*userpb.PublicUserInfo, 0, len(req.UserIds))
	for _, id := range req.UserIds {
		users = append(users, &userpb.PublicUserInfo{
			Uuid:     id,
			Nickname: "User_" + id,
			Avatar:   id + ".png",
		})
	}
	return &userpb.BatchGetPublicUserInfoResponse{Users: users}, nil
}

func TestFriendshipHTTPServer(t *testing.T) {
	oldUserClient := grpc_client.UserClient
	grpc_client.UserClient = &stubUserServiceClient{}
	defer func() {
		grpc_client.UserClient = oldUserClient
	}()

	store := &stubFriendshipStore{}
	applyStore := &stubFriendApplyStore{
		applies: map[string]*biz.FriendApply{
			"U_APP_PASS:U100": {Uuid: "FA_PASS", ApplicantId: "U_APP_PASS", FriendId: "U100", Status: apply_status.PENDING, Message: "你好，加个好友", Version: 1},
			"U_APP_REF:U100":  {Uuid: "FA_REF", ApplicantId: "U_APP_REF", FriendId: "U100", Status: apply_status.PENDING, Message: "", Version: 1},
			"U_APP_BLK:U100":  {Uuid: "FA_BLK", ApplicantId: "U_APP_BLK", FriendId: "U100", Status: apply_status.PENDING, Message: "广告", Version: 1},
		},
	}
	uc := biz.NewFriendshipUsecase(nil, nil, store, applyStore, nil, nil)
	svc := service.NewFriendshipService(uc)
	srv := NewHTTPServer(svc, &config.Config{
		JWTConfig: config.JWTConfig{Secret: "test-secret-key-1234567890123456"},
	})

	t.Run("unauthenticated request returns 401 without CORS headers", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/friends?page=1&pageSize=10", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		assert.Equal(t, http.StatusUnauthorized, rec.Code)
		assert.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))
	})

	t.Run("authenticated GET /friends extracts X-User-Id and returns 200", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/friends?page=1&pageSize=10", nil)
		req.Header.Set("X-User-Id", "U100")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		assert.Equal(t, http.StatusOK, rec.Code)
		assert.Empty(t, rec.Header().Get("Access-Control-Allow-Origin"))

		var body map[string]any
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	})

	t.Run("PUT /friends/remark binds camelCase JSON", func(t *testing.T) {
		payload := `{"friendId":"U200","remark":"Alice"}`

		req1 := httptest.NewRequest(http.MethodPut, "/friends/remark", bytes.NewBufferString(payload))
		req1.Header.Set("Content-Type", "application/json")
		req1.Header.Set("X-User-Id", "U100")
		rec1 := httptest.NewRecorder()
		srv.ServeHTTP(rec1, req1)

		assert.Equal(t, http.StatusOK, rec1.Code)
		assert.Equal(t, 1, store.remarkCalls)
	})

	t.Run("valid Bearer JWT succeeds and invalid Bearer JWT returns 401", func(t *testing.T) {
		token, err := jwt.GenerateAccessToken("U202", false)
		require.NoError(t, err)

		reqOK := httptest.NewRequest(http.MethodGet, "/friends?page=1&pageSize=10", nil)
		reqOK.Header.Set("Authorization", "Bearer "+token)
		recOK := httptest.NewRecorder()
		srv.ServeHTTP(recOK, reqOK)
		assert.Equal(t, http.StatusOK, recOK.Code)

		reqBad := httptest.NewRequest(http.MethodGet, "/friends?page=1&pageSize=10", nil)
		reqBad.Header.Set("Authorization", "Bearer invalid-token")
		reqBad.Header.Set("X-User-Id", "U202")
		recBad := httptest.NewRecorder()
		srv.ServeHTTP(recBad, reqBad)
		assert.Equal(t, http.StatusUnauthorized, recBad.Code)
	})

	t.Run("friend apply RESTful HTTP routes return raw message and enforce auth", func(t *testing.T) {
		unauthCases := []struct {
			method string
			path   string
			body   string
		}{
			{http.MethodPost, "/friends/applies", `{"friend_id":"U200"}`},
			{http.MethodGet, "/friends/applies?page=1&pageSize=10", ""},
			{http.MethodPut, "/friends/applies/approve", `{"applicant_id":"U_APP_PASS"}`},
			{http.MethodPut, "/friends/applies/refuse", `{"applicant_id":"U_APP_REF"}`},
			{http.MethodPut, "/friends/applies/block", `{"applicant_id":"U_APP_BLK"}`},
		}
		for _, tc := range unauthCases {
			var bodyReader *bytes.Buffer
			if tc.body != "" {
				bodyReader = bytes.NewBufferString(tc.body)
			} else {
				bodyReader = bytes.NewBuffer(nil)
			}
			reqUnauth := httptest.NewRequest(tc.method, tc.path, bodyReader)
			if tc.body != "" {
				reqUnauth.Header.Set("Content-Type", "application/json")
			}
			recUnauth := httptest.NewRecorder()
			srv.ServeHTTP(recUnauth, reqUnauth)
			assert.Equal(t, http.StatusUnauthorized, recUnauth.Code, "%s %s should return 401", tc.method, tc.path)
		}

		reqBadJWT := httptest.NewRequest(http.MethodPost, "/friends/applies", bytes.NewBufferString(`{"friend_id":"U200"}`))
		reqBadJWT.Header.Set("Content-Type", "application/json")
		reqBadJWT.Header.Set("Authorization", "Bearer invalid-token")
		reqBadJWT.Header.Set("X-User-Id", "U100")
		recBadJWT := httptest.NewRecorder()
		srv.ServeHTTP(recBadJWT, reqBadJWT)
		assert.Equal(t, http.StatusUnauthorized, recBadJWT.Code)

		reqApply := httptest.NewRequest(http.MethodPost, "/friends/applies", bytes.NewBufferString(`{"friend_id":"U200","message":"hi"}`))
		reqApply.Header.Set("Content-Type", "application/json")
		reqApply.Header.Set("X-User-Id", "U100")
		recApply := httptest.NewRecorder()
		srv.ServeHTTP(recApply, reqApply)
		require.Equal(t, http.StatusOK, recApply.Code)
		assert.Equal(t, 1, applyStore.created)
		require.NotNil(t, applyStore.applies["U100:U200"])
		assert.Equal(t, "hi", applyStore.applies["U100:U200"].Message)

		reqList := httptest.NewRequest(http.MethodGet, "/friends/applies?page=1&pageSize=10", nil)
		reqList.Header.Set("X-User-Id", "U100")
		recList := httptest.NewRecorder()
		srv.ServeHTTP(recList, reqList)
		require.Equal(t, http.StatusOK, recList.Code)

		var listResp struct {
			List []struct {
				ApplicantId string `json:"applicantId"`
				Message     string `json:"message"`
			} `json:"list"`
		}
		require.NoError(t, json.Unmarshal(recList.Body.Bytes(), &listResp))
		require.Len(t, listResp.List, 3)
		msgByApplicant := make(map[string]string, len(listResp.List))
		for _, item := range listResp.List {
			msgByApplicant[item.ApplicantId] = item.Message
		}
		assert.Equal(t, "你好，加个好友", msgByApplicant["U_APP_PASS"])
		assert.Equal(t, "", msgByApplicant["U_APP_REF"])
		assert.Equal(t, "广告", msgByApplicant["U_APP_BLK"])

		reqApprove := httptest.NewRequest(http.MethodPut, "/friends/applies/approve", bytes.NewBufferString(`{"applicant_id":"U_APP_PASS"}`))
		reqApprove.Header.Set("Content-Type", "application/json")
		reqApprove.Header.Set("X-User-Id", "U100")
		recApprove := httptest.NewRecorder()
		srv.ServeHTTP(recApprove, reqApprove)
		require.Equal(t, http.StatusOK, recApprove.Code)
		assert.Equal(t, int8(apply_status.AGREE), applyStore.applies["U_APP_PASS:U100"].Status)

		reqRefuse := httptest.NewRequest(http.MethodPut, "/friends/applies/refuse", bytes.NewBufferString(`{"applicant_id":"U_APP_REF"}`))
		reqRefuse.Header.Set("Content-Type", "application/json")
		reqRefuse.Header.Set("X-User-Id", "U100")
		recRefuse := httptest.NewRecorder()
		srv.ServeHTTP(recRefuse, reqRefuse)
		require.Equal(t, http.StatusOK, recRefuse.Code)
		assert.Equal(t, int8(apply_status.REFUSE), applyStore.applies["U_APP_REF:U100"].Status)

		reqBlock := httptest.NewRequest(http.MethodPut, "/friends/applies/block", bytes.NewBufferString(`{"applicant_id":"U_APP_BLK"}`))
		reqBlock.Header.Set("Content-Type", "application/json")
		reqBlock.Header.Set("X-User-Id", "U100")
		recBlock := httptest.NewRecorder()
		srv.ServeHTTP(recBlock, reqBlock)
		require.Equal(t, http.StatusOK, recBlock.Code)
		assert.Equal(t, int8(apply_status.BLOCKED), applyStore.applies["U_APP_BLK:U100"].Status)
	})

	t.Run("rejects identity spoofing on non-apply endpoints and unauthenticated apply calls", func(t *testing.T) {
		beforeRemarkCalls := store.remarkCalls
		beforeCreated := applyStore.created

		reqSpoofBody := httptest.NewRequest(http.MethodPut, "/friends/remark", bytes.NewBufferString(`{"user_id":"U_VICTIM","friend_id":"U200","remark":"spoof"}`))
		reqSpoofBody.Header.Set("Content-Type", "application/json")
		reqSpoofBody.Header.Set("X-User-Id", "U100")
		recSpoofBody := httptest.NewRecorder()
		srv.ServeHTTP(recSpoofBody, reqSpoofBody)
		assert.Equal(t, http.StatusForbidden, recSpoofBody.Code)
		assert.Equal(t, beforeRemarkCalls, store.remarkCalls)

		token, err := jwt.GenerateAccessToken("U202", false)
		require.NoError(t, err)
		reqSpoofQuery := httptest.NewRequest(http.MethodGet, "/friends?user_id=U_VICTIM&page=1&pageSize=10", nil)
		reqSpoofQuery.Header.Set("Authorization", "Bearer "+token)
		recSpoofQuery := httptest.NewRecorder()
		srv.ServeHTTP(recSpoofQuery, reqSpoofQuery)
		assert.Equal(t, http.StatusForbidden, recSpoofQuery.Code)

		reqUnauthSpoof := httptest.NewRequest(http.MethodPost, "/friends/applies", bytes.NewBufferString(`{"user_id":"U_VICTIM","friend_id":"U200"}`))
		reqUnauthSpoof.Header.Set("Content-Type", "application/json")
		recUnauthSpoof := httptest.NewRecorder()
		srv.ServeHTTP(recUnauthSpoof, reqUnauthSpoof)
		assert.Equal(t, http.StatusUnauthorized, recUnauthSpoof.Code)
		assert.Equal(t, beforeCreated, applyStore.created)
	})
}
