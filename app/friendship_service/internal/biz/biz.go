package biz

import (
	"context"
	"errors"

	"github.com/google/wire"
)

var ProviderSet = wire.NewSet(
	NewFriendshipUsecase,
)

var ErrDuplicateKey = errors.New("duplicate key")

type Transaction interface {
	InTx(ctx context.Context, fn func(ctx context.Context) error) error
}

type EventRecorder interface {
	Record(ctx context.Context, aggregateId, eventType string, payload []byte) error
}

func inTx(ctx context.Context, tx Transaction, fn func(context.Context) error) error {
	if tx == nil {
		return fn(ctx)
	}
	return tx.InTx(ctx, fn)
}
