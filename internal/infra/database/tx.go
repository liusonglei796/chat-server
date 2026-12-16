package database

import (
	"context"

	"gorm.io/gorm"
)

type txCtxKey struct{}

func WithTx(ctx context.Context, tx *gorm.DB) context.Context {
	return context.WithValue(ctx, txCtxKey{}, tx)
}

func GetDB(ctx context.Context, defaultDB *gorm.DB) *gorm.DB {
	if defaultDB == nil {
		if tx, ok := ctx.Value(txCtxKey{}).(*gorm.DB); ok && tx != nil {
			return tx.WithContext(ctx)
		}
		return nil
	}
	if tx, ok := ctx.Value(txCtxKey{}).(*gorm.DB); ok && tx != nil {
		return tx.WithContext(ctx)
	}
	return defaultDB.WithContext(ctx)
}

func ExecTx(ctx context.Context, db *gorm.DB, fn func(txCtx context.Context) error) error {
	if db == nil {
		return fn(ctx)
	}
	if _, ok := ctx.Value(txCtxKey{}).(*gorm.DB); ok {
		return fn(ctx)
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return fn(WithTx(ctx, tx))
	})
}
