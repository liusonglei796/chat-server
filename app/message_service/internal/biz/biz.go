package biz

import (
	"context"
	"errors"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/google/wire"
)

var ProviderSet = wire.NewSet(
	NewMessageUsecase,
	NewSessionUsecase,
	NewSessionEventHandler,
)

var ErrDuplicateKey = errors.New("duplicate key")

func isDuplicateKeyError(err error) bool {
	return errors.Is(err, ErrDuplicateKey) || kerrors.IsConflict(err)
}

type MessageStore interface {
	FindByUserIdsPaged(ctx context.Context, userOneId, userTwoId string, page, pageSize int) ([]Message, int64, error)
	FindByUserIdsCursor(ctx context.Context, userOneId, userTwoId, cursor string, pageSize int) (*CursorPageMessageResult, error)
	FindByGroupIdPaged(ctx context.Context, groupId string, page, pageSize int) ([]Message, int64, error)
	FindByGroupIdCursor(ctx context.Context, groupId, cursor string, pageSize int) (*CursorPageMessageResult, error)
	FindBySessionIdCursor(ctx context.Context, sessionId, cursor string, pageSize int) (*CursorPageMessageResult, error)
	FindBySessionIdSync(ctx context.Context, sessionId string, afterSeq int64, limit int) ([]Message, error)
	GetMaxSeqBySessionId(ctx context.Context, sessionId string) (int64, error)
	NextSeq(ctx context.Context, sessionId string) (int64, error)
	FindByUuid(ctx context.Context, uuid string) (*Message, error)
	UpdateContent(ctx context.Context, uuid, content string, msgType int8) (bool, error)
	Create(ctx context.Context, message *Message) error
}

type SessionStore interface {
	FindByUuid(ctx context.Context, uuid string) (*Session, error)
	FindBySendIdAndReceiveId(ctx context.Context, sendId, receiveId string) (*Session, error)
	FindBySendIdAndReceiveIdUnscoped(ctx context.Context, sendId, receiveId string) (*Session, error)
	FindBySendIdAndTypePaged(ctx context.Context, sendId string, receiveIdPrefix string, page, pageSize int) ([]Session, int64, error)
	FindBySendIdAndTypeCursor(ctx context.Context, sendId string, receiveIdPrefix, cursor string, pageSize int) (*CursorPageSessionResult, error)
	CreateSession(ctx context.Context, session *Session) error
	SoftDeleteByUuids(ctx context.Context, uuids []string) error
	SoftDeleteByUsers(ctx context.Context, userUuids []string) error
	UpdatePinStatus(ctx context.Context, uuid string, isPinned bool) error
	UpdateByReceiveId(ctx context.Context, receiveId string, updates map[string]interface{}) error
	UpdateLastMessage(ctx context.Context, sendId, receiveId, content string, msgType int8, msgTime time.Time, seqId int64) (bool, error)
}
