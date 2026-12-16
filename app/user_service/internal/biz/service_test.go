package biz

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"

	userpb "chat_server/api/gen/user"
	"chat_server/internal/infra/idempotency"
	"chat_server/internal/infra/jwt"
	"chat_server/pkg/constants"
	"chat_server/pkg/interceptor"
)

func init() {
	jwt.Init("user-biz-test-secret-key-12345678", 60, 168)
}

type fakeUserStore struct {
	Store
	users       map[string]UserInfo
	createCalls int
}

func (f *fakeUserStore) FindByUuids(_ context.Context, uuids []string) ([]UserInfo, error) {
	result := make([]UserInfo, 0, len(uuids))
	for _, uuid := range uuids {
		if usr, ok := f.users[uuid]; ok {
			result = append(result, usr)
		}
	}
	return result, nil
}

func (f *fakeUserStore) FindByUuid(_ context.Context, uuid string) (*UserInfo, error) {
	if usr, ok := f.users[uuid]; ok {
		return &usr, nil
	}
	return nil, kerrors.NotFound("DB_NOT_FOUND", "查询用户")
}

func (f *fakeUserStore) UpdateUserInfo(_ context.Context, user *UserInfo) error {
	if _, ok := f.users[user.Uuid]; !ok {
		return kerrors.NotFound("DB_NOT_FOUND", "更新用户")
	}
	f.users[user.Uuid] = *user
	return nil
}

func (f *fakeUserStore) UpdateUserInfoWithVersion(_ context.Context, user *UserInfo, expectedVersion int32) (bool, error) {
	current, ok := f.users[user.Uuid]
	if !ok {
		return false, kerrors.NotFound("DB_NOT_FOUND", "更新用户")
	}
	if expectedVersion > 0 && current.Version != expectedVersion {
		return false, nil
	}
	user.Version = expectedVersion + 1
	f.users[user.Uuid] = *user
	return true, nil
}

func (f *fakeUserStore) FindByNickname(_ context.Context, nickname string) (*UserInfo, error) {
	for _, u := range f.users {
		if u.Nickname == nickname {
			cpy := u
			return &cpy, nil
		}
	}
	return nil, kerrors.NotFound("DB_NOT_FOUND", "查询用户")
}

func (f *fakeUserStore) CreateUser(_ context.Context, user *UserInfo) error {
	f.createCalls++
	for _, u := range f.users {
		if u.Nickname == user.Nickname {
			return userpb.ErrorUserAlreadyExists("用户名已被占用")
		}
	}
	if f.users == nil {
		f.users = make(map[string]UserInfo)
	}
	f.users[user.Uuid] = *user
	return nil
}

type fakeTokenStore struct {
	mu        sync.Mutex
	tokens    map[string]UserToken
	upsertErr error
	findErr   error
	deleteErr error
}

func newFakeTokenStore() *fakeTokenStore {
	return &fakeTokenStore{
		tokens: make(map[string]UserToken),
	}
}

func (f *fakeTokenStore) Upsert(_ context.Context, token *UserToken) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.upsertErr != nil {
		return f.upsertErr
	}
	f.tokens[token.UserUuid] = *token
	return nil
}

func (f *fakeTokenStore) FindByUserUuid(_ context.Context, userUuid string) (*UserToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.findErr != nil {
		return nil, f.findErr
	}
	tok, ok := f.tokens[userUuid]
	if !ok {
		return nil, kerrors.NotFound("DB_NOT_FOUND", "token not found")
	}
	return &tok, nil
}

func (f *fakeTokenStore) DeleteByUserUuid(_ context.Context, userUuid string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	delete(f.tokens, userUuid)
	return nil
}

func (f *fakeTokenStore) DeleteByUserUuidAndTokenID(_ context.Context, userUuid, tokenID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	if cur, ok := f.tokens[userUuid]; ok && cur.RefreshTokenID == tokenID {
		delete(f.tokens, userUuid)
	}
	return nil
}

func (f *fakeTokenStore) get(userUuid string) (UserToken, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tok, ok := f.tokens[userUuid]
	return tok, ok
}

func TestBatchGetPublicUserInfo_PreservesOrderAndFiltersMissing(t *testing.T) {
	store := &fakeUserStore{
		users: map[string]UserInfo{
			"U1": {Uuid: "U1", Nickname: "Alice", Avatar: "a.png", Gender: 1, Birthday: "20000101", Signature: "hi"},
			"U3": {Uuid: "U3", Nickname: "Charlie", Avatar: "c.png", Gender: 0, Birthday: "19991231", Signature: "bye"},
		},
	}
	uc := NewUserUsecase(nil, store, nil, nil)

	rsp, err := uc.BatchGetPublicUserInfo(context.Background(), []string{"U1", "U2", "U3"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(rsp) != 2 {
		t.Fatalf("expected 2 users, got %d", len(rsp))
	}
	if rsp[0].Uuid != "U1" || rsp[0].Nickname != "Alice" {
		t.Errorf("unexpected first user: %+v", rsp[0])
	}
	if rsp[1].Uuid != "U3" || rsp[1].Nickname != "Charlie" {
		t.Errorf("unexpected second user: %+v", rsp[1])
	}
}

func TestUpdateUserInfo_PartialFieldsOnlyAndDirectRead(t *testing.T) {
	store := &fakeUserStore{
		users: map[string]UserInfo{
			"U1": {
				Uuid:      "U1",
				Nickname:  "OldName",
				Email:     "old@test.com",
				Birthday:  "20000101",
				Signature: "old sig",
				Avatar:    "old.png",
				Version:   1,
			},
		},
	}
	uc := NewUserUsecase(nil, store, nil, nil)

	newName := "NewName"
	newSig := "new sig"
	err := uc.UpdateUserInfo(context.Background(), "U1", UpdateUserInfoRequest{
		Nickname:  &newName,
		Signature: &newSig,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	updated := store.users["U1"]
	if updated.Nickname != "NewName" {
		t.Errorf("expected nickname NewName, got %s", updated.Nickname)
	}
	if updated.Signature != "new sig" {
		t.Errorf("expected signature 'new sig', got %s", updated.Signature)
	}
	if updated.Version != 2 {
		t.Errorf("expected version 2, got %d", updated.Version)
	}

	gotInfo, err := uc.GetUserInfo(context.Background(), "U1", "U1")
	if err != nil {
		t.Fatalf("GetUserInfo failed: %v", err)
	}
	if gotInfo.Nickname != "NewName" || gotInfo.Version != 2 {
		t.Fatalf("expected NewName v2 from direct DB read, got %+v", gotInfo)
	}
	gotPub, err := uc.GetPublicUserInfo(context.Background(), "U1")
	if err != nil {
		t.Fatalf("GetPublicUserInfo failed: %v", err)
	}
	if gotPub.Nickname != "NewName" || gotPub.Signature != "new sig" {
		t.Fatalf("expected NewName from GetPublicUserInfo, got %+v", gotPub)
	}

	staleVersion := int32(1)
	err = uc.UpdateUserInfo(context.Background(), "U1", UpdateUserInfoRequest{
		Nickname: &newName,
		Version:  &staleVersion,
	})
	if err == nil {
		t.Fatal("expected conflict error on stale version, got nil")
	}
	if updated.Email != "old@test.com" || updated.Birthday != "20000101" || updated.Avatar != "old.png" {
		t.Errorf("unmodified fields were altered: %+v", updated)
	}
}

func TestUserUsecase_Register_Idempotent(t *testing.T) {
	ctx := context.Background()
	store := &fakeUserStore{users: make(map[string]UserInfo)}
	idempStore := idempotency.NewMemoryStore()

	uc := NewUserUsecase(nil, store, nil, idempStore)

	req := RegisterRequest{
		Username:    "alice_idempotent",
		Password:    "password123",
		ClientToken: "client-token-8888",
	}

	rsp1, err1 := uc.Register(ctx, req, "127.0.0.1")
	if err1 != nil {
		t.Fatalf("first Register failed: %v", err1)
	}
	if rsp1.Uuid == "" {
		t.Fatal("expected non-empty uuid")
	}
	if len(store.users) != 1 {
		t.Fatalf("expected 1 user in store, got %d", len(store.users))
	}
	if rec, ok := idempStore.Get("alice_idempotent", "Register", "client-token-8888"); !ok || rec.Status != idempotency.StatusSuccess {
		t.Fatalf("expected persisted SUCCESS idempotency record, got ok=%v rec=%+v", ok, rec)
	}

	rsp2, err2 := uc.Register(ctx, req, "127.0.0.1")
	if err2 != nil {
		t.Fatalf("replay Register failed: %v", err2)
	}
	if rsp2.Uuid != rsp1.Uuid {
		t.Fatalf("expected replayed uuid %s, got %s", rsp1.Uuid, rsp2.Uuid)
	}
	if store.createCalls != 1 {
		t.Fatalf("expected CreateUser called exactly once (replayed on 2nd call), got %d", store.createCalls)
	}
	if len(store.users) != 1 {
		t.Fatalf("expected still exactly 1 user in store, got %d", len(store.users))
	}

	reqNoToken := RegisterRequest{
		Username: "alice_idempotent",
		Password: "password123",
	}
	_, err3 := uc.Register(ctx, reqNoToken, "127.0.0.1")
	if err3 == nil {
		t.Fatal("expected duplicate username error, got nil")
	}
	if !userpb.IsUserAlreadyExists(err3) {
		t.Errorf("expected UserAlreadyExists, got %v", err3)
	}
	if idempStore.Len() != 1 {
		t.Fatalf("expected empty ClientToken to bypass idempotency store, got len=%d", idempStore.Len())
	}
}

func TestUserInfo_SetAndCheckPassword(t *testing.T) {
	u := &UserInfo{}
	if err := u.SetPassword("s3cr3t!"); err != nil {
		t.Fatalf("SetPassword failed: %v", err)
	}
	if u.Password == "" || u.Password == "s3cr3t!" {
		t.Fatalf("expected hashed password, got %q", u.Password)
	}
	if !u.CheckPassword("s3cr3t!") {
		t.Fatal("expected CheckPassword to return true for matching password")
	}
	if u.CheckPassword("wrong") {
		t.Fatal("expected CheckPassword to return false for wrong password")
	}
}

type duplicateCreateStore struct {
	fakeUserStore
}

func (d *duplicateCreateStore) CreateUser(_ context.Context, _ *UserInfo) error {
	return ErrDuplicateKey
}

func TestUserUsecase_Register_DuplicateKeyError(t *testing.T) {
	store := &duplicateCreateStore{
		fakeUserStore: fakeUserStore{users: make(map[string]UserInfo)},
	}
	uc := NewUserUsecase(nil, store, nil, nil)
	_, err := uc.Register(context.Background(), RegisterRequest{
		Username: "race_user",
		Password: "password123",
	}, "127.0.0.1")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !userpb.IsUserAlreadyExists(err) {
		t.Fatalf("expected UserAlreadyExists, got %v", err)
	}
}

func TestLogin_UpsertsToken_OverwritesPreviousSession_AndValidatesRefreshToken(t *testing.T) {
	ctx := context.Background()
	u := UserInfo{
		Uuid:      "U300",
		Nickname:  "sso_user",
		CreatedAt: time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	if err := u.SetPassword("pw123456"); err != nil {
		t.Fatalf("SetPassword failed: %v", err)
	}

	userStore := &fakeUserStore{users: map[string]UserInfo{"U300": u}}
	tokenStore := newFakeTokenStore()
	uc := NewUserUsecase(nil, userStore, tokenStore, nil)
	authUC := NewAuthUsecase(tokenStore, userStore)

	beforeLogin := time.Now()
	rsp1, err := uc.Login(ctx, LoginRequest{Username: "sso_user", Password: "pw123456"}, "127.0.0.1")
	if err != nil {
		t.Fatalf("first Login failed: %v", err)
	}
	tok1, ok := tokenStore.get("U300")
	if !ok {
		t.Fatal("expected token row upserted in TokenStore")
	}
	if tok1.AccessToken != rsp1.AccessToken || tok1.RefreshTokenID == "" {
		t.Fatalf("unexpected persisted token: %+v", tok1)
	}
	wantAccessMin := beforeLogin.Add(time.Duration(constants.SSO_TOKEN_EXPIRY_HOURS)*time.Hour - time.Minute)
	wantRefreshMin := beforeLogin.Add(time.Duration(constants.REFRESH_TOKEN_EXPIRY_HOURS)*time.Hour - time.Minute)
	if tok1.AccessExpiresAt.Before(wantAccessMin) || tok1.RefreshExpiresAt.Before(wantRefreshMin) {
		t.Fatalf("unexpected token expiries: access=%v refresh=%v", tok1.AccessExpiresAt, tok1.RefreshExpiresAt)
	}

	valid, err := authUC.ValidateTokenID(ctx, "U300", tok1.RefreshTokenID)
	if err != nil || !valid {
		t.Fatalf("expected first refresh token valid, got (%v, %v)", valid, err)
	}
	wrongValid, err := authUC.ValidateTokenID(ctx, "U300", "wrong-token-id")
	if err != nil || wrongValid {
		t.Fatalf("expected mismatched token id invalid, got (%v, %v)", wrongValid, err)
	}

	rsp2, err := uc.Login(ctx, LoginRequest{Username: "sso_user", Password: "pw123456"}, "127.0.0.2")
	if err != nil {
		t.Fatalf("second Login failed: %v", err)
	}
	tok2, ok := tokenStore.get("U300")
	if !ok || tok2.AccessToken != rsp2.AccessToken {
		t.Fatalf("expected overwritten token row, got ok=%v tok=%+v", ok, tok2)
	}
	if tok2.RefreshTokenID == tok1.RefreshTokenID {
		t.Fatal("expected second login to issue a new refresh token ID")
	}

	oldStillValid, err := authUC.ValidateTokenID(ctx, "U300", tok1.RefreshTokenID)
	if err != nil || oldStillValid {
		t.Fatalf("expected old refresh token revoked by newer login, got (%v, %v)", oldStillValid, err)
	}
	newValid, err := authUC.ValidateTokenID(ctx, "U300", tok2.RefreshTokenID)
	if err != nil || !newValid {
		t.Fatalf("expected newer refresh token valid, got (%v, %v)", newValid, err)
	}

	claims1, err := jwt.ParseToken(rsp1.AccessToken)
	if err != nil || claims1.TokenID != tok1.RefreshTokenID {
		t.Fatalf("expected first access token to carry matching TokenID=%q, got claims=%+v err=%v", tok1.RefreshTokenID, claims1, err)
	}
	claims2, err := jwt.ParseToken(rsp2.AccessToken)
	if err != nil || claims2.TokenID != tok2.RefreshTokenID {
		t.Fatalf("expected second access token to carry matching TokenID=%q, got claims=%+v err=%v", tok2.RefreshTokenID, claims2, err)
	}

	if err := uc.LogoutSession(ctx, "U300", tok1.RefreshTokenID); err != nil {
		t.Fatalf("stale LogoutSession failed: %v", err)
	}
	stillValidAfterStaleLogout, err := authUC.ValidateTokenID(ctx, "U300", tok2.RefreshTokenID)
	if err != nil || !stillValidAfterStaleLogout {
		t.Fatalf("expected stale LogoutSession not to revoke newer session, got (%v, %v)", stillValidAfterStaleLogout, err)
	}
	if err := uc.LogoutSession(ctx, "U300", tok2.RefreshTokenID); err != nil {
		t.Fatalf("current LogoutSession failed: %v", err)
	}
	validAfterCurrentLogout, err := authUC.ValidateTokenID(ctx, "U300", tok2.RefreshTokenID)
	if err != nil || validAfterCurrentLogout {
		t.Fatalf("expected current LogoutSession to revoke current session, got (%v, %v)", validAfterCurrentLogout, err)
	}

	tokenStore.upsertErr = errors.New("mysql write failed")
	if _, err := uc.Login(ctx, LoginRequest{Username: "sso_user", Password: "pw123456"}, "127.0.0.3"); !userpb.IsServerBusy(err) {
		t.Fatalf("expected ServerBusy on TokenStore.Upsert error, got %v", err)
	}
}

func TestAuthUsecase_ValidateTokenID_ExpiryMissingAndNilStore(t *testing.T) {
	ctx := context.Background()
	userStore := &fakeUserStore{users: map[string]UserInfo{"U301": {Uuid: "U301"}}}
	tokenStore := newFakeTokenStore()
	authUC := NewAuthUsecase(tokenStore, userStore)

	valid, err := authUC.ValidateTokenID(ctx, "U301", "any-token")
	if err != nil || valid {
		t.Fatalf("expected (false, nil) for missing token row, got (%v, %v)", valid, err)
	}

	tokenStore.tokens["U301"] = UserToken{
		UserUuid:         "U301",
		AccessToken:      "acc",
		RefreshTokenID:   "expired-tid",
		AccessExpiresAt:  time.Now().Add(-2 * time.Hour),
		RefreshExpiresAt: time.Now().Add(-time.Second),
	}
	valid, err = authUC.ValidateTokenID(ctx, "U301", "expired-tid")
	if err != nil || valid {
		t.Fatalf("expected (false, nil) for expired refresh token, got (%v, %v)", valid, err)
	}

	tokenStore.findErr = errors.New("mysql connection lost")
	valid, err = authUC.ValidateTokenID(ctx, "U301", "expired-tid")
	if err == nil || valid {
		t.Fatalf("expected DB error propagated, got (%v, %v)", valid, err)
	}

	nilAuthUC := NewAuthUsecase(nil, userStore)
	valid, err = nilAuthUC.ValidateTokenID(ctx, "U301", "any")
	if err != nil || !valid {
		t.Fatalf("expected (true, nil) when tokenStore is nil, got (%v, %v)", valid, err)
	}
}

func TestLogoutAndKickUser_DeletesTokenRow(t *testing.T) {
	ctx := context.Background()

	t.Run("Logout deletes user_token row and invalidates ValidateTokenID", func(t *testing.T) {
		userStore := &fakeUserStore{users: map[string]UserInfo{"U200": {Uuid: "U200"}}}
		tokenStore := newFakeTokenStore()
		tokenStore.tokens["U200"] = UserToken{
			UserUuid:         "U200",
			AccessToken:      "jwt-access-token",
			RefreshTokenID:   "refresh-token-id-1",
			AccessExpiresAt:  time.Now().Add(time.Hour),
			RefreshExpiresAt: time.Now().Add(24 * time.Hour),
		}

		uc := NewUserUsecase(nil, userStore, tokenStore, nil)
		authUC := NewAuthUsecase(tokenStore, userStore)

		validBefore, err := authUC.ValidateTokenID(ctx, "U200", "refresh-token-id-1")
		if err != nil || !validBefore {
			t.Fatalf("expected refresh token valid before logout, got (%v, %v)", validBefore, err)
		}

		if err := uc.Logout(ctx, "U200"); err != nil {
			t.Fatalf("Logout failed: %v", err)
		}
		if _, exists := tokenStore.get("U200"); exists {
			t.Fatal("expected user_token row deleted on Logout")
		}

		validAfter, err := authUC.ValidateTokenID(ctx, "U200", "refresh-token-id-1")
		if err != nil || validAfter {
			t.Fatalf("expected refresh token invalidated after logout, got (%v, %v)", validAfter, err)
		}

		tokenStore.deleteErr = errors.New("mysql delete error")
		if err := uc.Logout(ctx, "U200"); !userpb.IsServerBusy(err) {
			t.Fatalf("expected ServerBusy on Logout delete failure, got %v", err)
		}
	})

	t.Run("KickUser deletes user_token row and checks user existence", func(t *testing.T) {
		userStore := &fakeUserStore{users: map[string]UserInfo{"U201": {Uuid: "U201"}}}
		tokenStore := newFakeTokenStore()
		tokenStore.tokens["U201"] = UserToken{
			UserUuid:         "U201",
			AccessToken:      "jwt-access-token",
			RefreshTokenID:   "refresh-token-id-2",
			AccessExpiresAt:  time.Now().Add(time.Hour),
			RefreshExpiresAt: time.Now().Add(24 * time.Hour),
		}

		uc := NewUserUsecase(nil, userStore, tokenStore, nil)
		authUC := NewAuthUsecase(tokenStore, userStore)

		if err := uc.KickUser(ctx, "U_MISSING"); !userpb.IsUserNotFound(err) {
			t.Fatalf("expected UserNotFound for unknown user, got %v", err)
		}

		if err := uc.KickUser(ctx, "U201"); err != nil {
			t.Fatalf("KickUser failed: %v", err)
		}
		if _, exists := tokenStore.get("U201"); exists {
			t.Fatal("expected user_token row deleted on KickUser")
		}
		validAfter, err := authUC.ValidateTokenID(ctx, "U201", "refresh-token-id-2")
		if err != nil || validAfter {
			t.Fatalf("expected refresh token invalidated after KickUser, got (%v, %v)", validAfter, err)
		}

		tokenStore.deleteErr = errors.New("mysql delete error")
		if err := uc.KickUser(ctx, "U201"); !userpb.IsServerBusy(err) {
			t.Fatalf("expected ServerBusy on KickUser delete failure, got %v", err)
		}
	})
}

func TestLogin_AntiIdempotency_AlwaysIssuesFreshTokens(t *testing.T) {
	u := UserInfo{
		Uuid:      "U399",
		Nickname:  "anti_idemp_user",
		CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	if err := u.SetPassword("pw123456"); err != nil {
		t.Fatalf("SetPassword failed: %v", err)
	}

	userStore := &fakeUserStore{users: map[string]UserInfo{"U399": u}}
	tokenStore := newFakeTokenStore()
	idempStore := idempotency.NewMemoryStore()
	uc := NewUserUsecase(nil, userStore, tokenStore, idempStore)

	ctx := interceptor.ContextWithIdempotencyKey(context.Background(), "same-login-key")
	rsp1, err := uc.Login(ctx, LoginRequest{Username: "anti_idemp_user", Password: "pw123456"}, "127.0.0.1")
	if err != nil {
		t.Fatalf("first Login failed: %v", err)
	}
	rsp2, err := uc.Login(ctx, LoginRequest{Username: "anti_idemp_user", Password: "pw123456"}, "127.0.0.1")
	if err != nil {
		t.Fatalf("second Login failed: %v", err)
	}

	if rsp1.AccessToken == rsp2.AccessToken {
		t.Fatal("Login replayed identical AccessToken; Login is AntiIdempotency and must issue fresh tokens every call")
	}
	if rsp1.RefreshToken == rsp2.RefreshToken {
		t.Fatal("Login replayed identical RefreshToken; Login is AntiIdempotency and must issue fresh tokens every call")
	}
	if idempStore.Len() != 0 {
		t.Fatalf("Login must never persist idempotency_record entries, got %d", idempStore.Len())
	}
}
