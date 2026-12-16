package interceptor

import "context"

type UserContextKey string

const (
	UserIDKey      UserContextKey = "x-user-id"
	IdempotencyKey UserContextKey = "x-idempotency-key"
)

func GetUserIDFromContext(ctx context.Context) string {
	userID, ok := ctx.Value(UserIDKey).(string)
	if ok {
		return userID
	}
	return ""
}

func ContextWithIdempotencyKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, IdempotencyKey, key)
}

func GetIdempotencyKeyFromContext(ctx context.Context) string {
	key, ok := ctx.Value(IdempotencyKey).(string)
	if ok {
		return key
	}
	return ""
}
