package idempotency

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"

	"chat_server/internal/infra/database"
	"chat_server/internal/infra/dberr"
	"chat_server/pkg/interceptor"
)

const (
	DefaultProcessingLease = 30 * time.Second

	defaultPersistTimeout = 3 * time.Second
)

var (
	ErrProcessing = errors.New("idempotency request is processing")
	ErrConflict   = errors.New("idempotency key belongs to another request")
)

type Status string

const (
	StatusProcessing Status = "PROCESSING"
	StatusSuccess    Status = "SUCCESS"
	StatusFail       Status = "FAIL"
)

type Record struct {
	ID             uint      `gorm:"primaryKey"`
	UserID         string    `gorm:"size:64;not null;uniqueIndex:uk_idempotency"`
	Operation      string    `gorm:"size:128;not null;uniqueIndex:uk_idempotency"`
	IdempotencyKey string    `gorm:"size:128;not null;uniqueIndex:uk_idempotency"`
	Status         Status    `gorm:"size:20;not null"`
	Retryable      bool      `gorm:"not null;default:false"`
	ErrorCode      int       `gorm:"default:0"`
	Response       []byte    `gorm:"type:json"`
	CreatedAt      time.Time `gorm:"not null"`
	UpdatedAt      time.Time `gorm:"not null"`
}

func (Record) TableName() string { return "idempotency_record" }

type Store interface {
	Begin(ctx context.Context, userID, operation, key string) (*Record, error)
	Complete(ctx context.Context, recordID uint, response []byte) error
	Fail(ctx context.Context, recordID uint, err error) error
}

type storeConfig struct {
	processingLease time.Duration
	now             func() time.Time
}

func defaultStoreConfig() storeConfig {
	return storeConfig{
		processingLease: DefaultProcessingLease,
		now:             time.Now,
	}
}

type StoreOption func(*storeConfig)

func WithProcessingLease(d time.Duration) StoreOption {
	return func(c *storeConfig) {
		c.processingLease = d
	}
}

func WithClock(now func() time.Time) StoreOption {
	return func(c *storeConfig) {
		if now != nil {
			c.now = now
		}
	}
}

type GormStore struct {
	db              *gorm.DB
	processingLease time.Duration
	now             func() time.Time
}

func NewGormStore(db *gorm.DB, opts ...StoreOption) Store {
	cfg := defaultStoreConfig()
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return &GormStore{
		db:              db,
		processingLease: cfg.processingLease,
		now:             cfg.now,
	}
}

func (s *GormStore) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func isDuplicateKeyError(err error) bool {
	return errors.Is(err, gorm.ErrDuplicatedKey) || dberr.IsDuplicateKey(err)
}

func (s *GormStore) Begin(ctx context.Context, userID, operation, key string) (*Record, error) {
	db := database.GetDB(ctx, s.db)
	if db == nil {
		return nil, errors.New("idempotency database is nil")
	}

	const maxCreateRetries = 3
	for attempt := 0; attempt < maxCreateRetries; attempt++ {
		now := s.currentTime()

		var record Record
		err := db.Where("user_id = ? AND operation = ? AND idempotency_key = ?", userID, operation, key).
			First(&record).Error
		if err == nil {
			switch record.Status {
			case StatusProcessing:
				if s.processingLease > 0 && !record.UpdatedAt.IsZero() {
					cutoff := now.Add(-s.processingLease)
					if !record.UpdatedAt.After(cutoff) {
						res := db.Model(&Record{}).
							Where(
								"id = ? AND user_id = ? AND operation = ? AND idempotency_key = ? AND status = ? AND updated_at <= ?",
								record.ID, userID, operation, key, StatusProcessing, cutoff,
							).
							Updates(map[string]interface{}{
								"updated_at": now,
							})
						if res.Error != nil {
							return nil, res.Error
						}
						if res.RowsAffected == 0 {
							return nil, ErrProcessing
						}
						record.UpdatedAt = now
						return &record, nil
					}
				}
				return nil, ErrProcessing
			case StatusSuccess:
				return &record, nil
			case StatusFail:
				if !record.Retryable {
					return &record, nil
				}
				res := db.Model(&Record{}).
					Where("id = ? AND status = ? AND retryable = ?", record.ID, StatusFail, true).
					Updates(map[string]interface{}{
						"status":     StatusProcessing,
						"updated_at": now,
					})
				if res.Error != nil {
					return nil, res.Error
				}
				if res.RowsAffected == 0 {
					return nil, ErrProcessing
				}
				record.Status = StatusProcessing
				record.UpdatedAt = now
				return &record, nil
			}
			return nil, ErrConflict
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}

		record = Record{
			UserID:         userID,
			Operation:      operation,
			IdempotencyKey: key,
			Status:         StatusProcessing,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
		if err := db.Create(&record).Error; err != nil {
			if isDuplicateKeyError(err) && attempt+1 < maxCreateRetries {
				continue
			}
			return nil, err
		}
		return &record, nil
	}

	return nil, ErrProcessing
}

func (s *GormStore) Complete(ctx context.Context, recordID uint, response []byte) error {
	db := database.GetDB(ctx, s.db)
	if db == nil {
		return errors.New("idempotency database is nil")
	}
	if !json.Valid(response) {
		return errors.New("idempotency response is not valid JSON")
	}
	return db.Model(&Record{}).Where("id = ? AND status = ?", recordID, StatusProcessing).
		Updates(map[string]interface{}{
			"status":     StatusSuccess,
			"response":   response,
			"updated_at": s.currentTime(),
		}).Error
}

func (s *GormStore) Fail(ctx context.Context, recordID uint, err error) error {
	db := database.GetDB(ctx, s.db)
	if db == nil {
		return errors.New("idempotency database is nil")
	}
	retryable, code, msg := isRetryable(err)
	resp, _ := json.Marshal(map[string]interface{}{
		"code":    code,
		"message": msg,
	})
	return db.Model(&Record{}).Where("id = ? AND status = ?", recordID, StatusProcessing).
		Updates(map[string]interface{}{
			"status":     StatusFail,
			"retryable":  retryable,
			"error_code": code,
			"response":   resp,
			"updated_at": s.currentTime(),
		}).Error
}

func isRetryable(err error) (bool, int, string) {
	if err == nil {
		return true, 0, ""
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true, http.StatusGatewayTimeout, "请求超时"
	}
	var ke *kerrors.Error
	if errors.As(err, &ke) {
		return isRetryableHTTPCode(int(ke.Code), ke.Message)
	}
	if _, ok := status.FromError(err); ok {
		converted := kerrors.FromError(err)
		return isRetryableHTTPCode(int(converted.Code), converted.Message)
	}
	return false, http.StatusServiceUnavailable, err.Error()
}

func isRetryableHTTPCode(code int, msg string) (bool, int, string) {
	switch code {
	case http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound:
		return false, code, msg
	default:
		return true, code, msg
	}
}

func ExecuteJSON[T any](
	ctx context.Context,
	store Store,
	userID, operation, key string,
	fn func(execCtx context.Context) (*T, error),
) (*T, bool, error) {
	if store == nil || key == "" {
		res, err := fn(ctx)
		return res, false, err
	}

	record, err := store.Begin(ctx, userID, operation, key)
	if err != nil {
		if errors.Is(err, ErrProcessing) {
			return nil, false, kerrors.New(http.StatusTooManyRequests, "IDEMPOTENCY_PROCESSING", "正在处理中，请勿重复提交")
		}
		return nil, false, err
	}

	if record.Status == StatusSuccess {
		if len(record.Response) == 0 {
			return new(T), true, nil
		}
		var replay T
		if err := json.Unmarshal(record.Response, &replay); err != nil {
			return nil, false, fmt.Errorf("unmarshal idempotency response: %w", err)
		}
		return &replay, true, nil
	}

	if record.Status == StatusFail && !record.Retryable {
		code := record.ErrorCode
		if code == 0 {
			code = http.StatusBadRequest
		}
		return nil, false, kerrors.New(code, "IDEMPOTENCY_FAILED", "前序请求已终态失败，不可重试")
	}

	res, err := fn(ctx)
	if err != nil {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultPersistTimeout)
		defer cancel()
		_ = store.Fail(persistCtx, record.ID, err)
		return nil, false, err
	}

	respBytes, mErr := json.Marshal(res)
	if mErr == nil {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultPersistTimeout)
		defer cancel()
		_ = store.Complete(persistCtx, record.ID, respBytes)
	}

	return res, false, nil
}

func ContextWithKey(ctx context.Context, key string) context.Context {
	return interceptor.ContextWithIdempotencyKey(ctx, key)
}

func KeyFromContext(ctx context.Context) string {
	return interceptor.GetIdempotencyKeyFromContext(ctx)
}
