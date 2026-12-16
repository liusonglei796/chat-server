package server

import (
	"context"

	"github.com/google/wire"

	authpb "chat_server/api/gen/auth"
	"chat_server/app/user_service/internal/service"
	"chat_server/internal/middleware"
)

var ProviderSet = wire.NewSet(NewGRPCServer, NewHTTPServer)

func newSessionTokenValidator(authServer *service.AuthService) middleware.TokenValidatorFunc {
	return func(ctx context.Context, userID, tokenID string) (bool, error) {
		if authServer == nil {
			return true, nil
		}
		rsp, err := authServer.ValidateTokenID(ctx, &authpb.ValidateTokenIDRequest{
			UserId:  userID,
			TokenId: tokenID,
		})
		if err != nil {
			return false, err
		}
		if rsp == nil {
			return false, nil
		}
		return rsp.IsValid, nil
	}
}
