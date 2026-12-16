package idempotency

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

var _ Store = (*MemoryStore)(nil)

type MemoryStore struct {
	mu              sync.Mutex
	records         map[string]*Record
	byID            map[uint]*Record
	nextID          uint
	processingLease time.Duration
	now             func() time.Time
}

func NewMemoryStore(opts ...StoreOption) *MemoryStore {
	cfg := defaultStoreConfig()
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return &MemoryStore{
		records:         make(map[string]*Record),
		byID:            make(map[uint]*Record),
		processingLease: cfg.processingLease,
		now:             cfg.now,
	}
}

func (s *MemoryStore) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func memoryRecordKey(userID, operation, key string) string {
	return userID + "\x00" + operation + "\x00" + key
}

func cloneRecord(r *Record) *Record {
	if r == nil {
		return nil
	}
	cp := *r
	if r.Response != nil {
		cp.Response = append([]byte(nil), r.Response...)
	}
	return &cp
}

func (s *MemoryStore) Begin(ctx context.Context, userID, operation, key string) (*Record, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.currentTime()
	compositeKey := memoryRecordKey(userID, operation, key)
	if rec, exists := s.records[compositeKey]; exists {
		switch rec.Status {
		case StatusProcessing:
			if s.processingLease > 0 && !rec.UpdatedAt.IsZero() && !rec.UpdatedAt.After(now.Add(-s.processingLease)) {
				rec.UpdatedAt = now
				return cloneRecord(rec), nil
			}
			return nil, ErrProcessing
		case StatusSuccess:
			return cloneRecord(rec), nil
		case StatusFail:
			if !rec.Retryable {
				return cloneRecord(rec), nil
			}
			rec.Status = StatusProcessing
			rec.UpdatedAt = now
			return cloneRecord(rec), nil
		default:
			return nil, ErrConflict
		}
	}

	s.nextID++
	rec := &Record{
		ID:             s.nextID,
		UserID:         userID,
		Operation:      operation,
		IdempotencyKey: key,
		Status:         StatusProcessing,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	s.records[compositeKey] = rec
	s.byID[rec.ID] = rec
	return cloneRecord(rec), nil
}

func (s *MemoryStore) Complete(ctx context.Context, recordID uint, response []byte) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if !json.Valid(response) {
		return errors.New("idempotency response is not valid JSON")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	rec, exists := s.byID[recordID]
	if !exists || rec.Status != StatusProcessing {
		return nil
	}
	rec.Status = StatusSuccess
	rec.Response = append([]byte(nil), response...)
	rec.UpdatedAt = s.currentTime()
	return nil
}

func (s *MemoryStore) Fail(ctx context.Context, recordID uint, err error) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	retryable, code, msg := isRetryable(err)
	resp, _ := json.Marshal(map[string]interface{}{
		"code":    code,
		"message": msg,
	})

	s.mu.Lock()
	defer s.mu.Unlock()

	rec, exists := s.byID[recordID]
	if !exists || rec.Status != StatusProcessing {
		return nil
	}
	rec.Status = StatusFail
	rec.Retryable = retryable
	rec.ErrorCode = code
	rec.Response = resp
	rec.UpdatedAt = s.currentTime()
	return nil
}

func (s *MemoryStore) Get(userID, operation, key string) (*Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.records[memoryRecordKey(userID, operation, key)]
	if !ok {
		return nil, false
	}
	return cloneRecord(rec), true
}

func (s *MemoryStore) Seed(rec *Record) *Record {
	if rec == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	stored := cloneRecord(rec)
	now := s.currentTime()
	if stored.ID == 0 {
		s.nextID++
		stored.ID = s.nextID
	} else if stored.ID > s.nextID {
		s.nextID = stored.ID
	}
	if stored.CreatedAt.IsZero() {
		stored.CreatedAt = now
	}
	if stored.UpdatedAt.IsZero() {
		stored.UpdatedAt = now
	}
	compositeKey := memoryRecordKey(stored.UserID, stored.Operation, stored.IdempotencyKey)
	if old, exists := s.records[compositeKey]; exists && old.ID != stored.ID {
		delete(s.byID, old.ID)
	}
	s.records[compositeKey] = stored
	s.byID[stored.ID] = stored
	return cloneRecord(stored)
}

func (s *MemoryStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.records)
}
