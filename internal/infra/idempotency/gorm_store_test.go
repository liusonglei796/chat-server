package idempotency

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	mysqldriver "gorm.io/driver/mysql"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

type scriptedStep struct {
	expectSubstr string
	checkCtx     func(t *testing.T, ctx context.Context)
	checkArgs    func(t *testing.T, args []driver.NamedValue)
	columns      []string
	rows         [][]driver.Value
	rowsAffected int64
	lastInsertID int64
	err          error
}

type scriptedDB struct {
	t     *testing.T
	mu    sync.Mutex
	steps []scriptedStep
	idx   int
}

func (s *scriptedDB) next(query string, ctx context.Context, args []driver.NamedValue) scriptedStep {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.idx >= len(s.steps) {
		s.t.Fatalf("unexpected extra SQL query #%d: %s", s.idx, query)
	}
	step := s.steps[s.idx]
	s.idx++
	if step.expectSubstr != "" && !strings.Contains(strings.ToUpper(query), strings.ToUpper(step.expectSubstr)) {
		s.t.Fatalf("SQL step #%d mismatch: got %q, want substring %q", s.idx-1, query, step.expectSubstr)
	}
	if step.checkCtx != nil {
		step.checkCtx(s.t, ctx)
	}
	if step.checkArgs != nil {
		step.checkArgs(s.t, args)
	}
	return step
}

func (s *scriptedDB) assertDrained() {
	s.mu.Lock()
	defer s.mu.Unlock()
	assert.Equal(s.t, len(s.steps), s.idx, "not all scripted SQL steps were executed")
}

type scriptedConnector struct{ db *scriptedDB }

func (c *scriptedConnector) Connect(context.Context) (driver.Conn, error) {
	return &scriptedConn{db: c.db}, nil
}
func (c *scriptedConnector) Driver() driver.Driver { return scriptedDriver{} }

type scriptedDriver struct{}

func (scriptedDriver) Open(string) (driver.Conn, error) { return nil, driver.ErrSkip }

type scriptedConn struct{ db *scriptedDB }

func (c *scriptedConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *scriptedConn) Close() error                        { return nil }
func (c *scriptedConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }

func (c *scriptedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	step := c.db.next(query, ctx, args)
	if step.err != nil {
		return nil, step.err
	}
	return &scriptedRows{columns: step.columns, rows: step.rows}, nil
}

func (c *scriptedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	step := c.db.next(query, ctx, args)
	if step.err != nil {
		return nil, step.err
	}
	return scriptedResult{lastInsertID: step.lastInsertID, rowsAffected: step.rowsAffected}, nil
}

type scriptedResult struct {
	lastInsertID int64
	rowsAffected int64
}

func (r scriptedResult) LastInsertId() (int64, error) { return r.lastInsertID, nil }
func (r scriptedResult) RowsAffected() (int64, error) { return r.rowsAffected, nil }

type scriptedRows struct {
	columns []string
	rows    [][]driver.Value
	pos     int
}

func (r *scriptedRows) Columns() []string { return r.columns }
func (r *scriptedRows) Close() error      { return nil }
func (r *scriptedRows) Next(dest []driver.Value) error {
	if r.pos >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.pos])
	r.pos++
	return nil
}

var recordColumns = []string{
	"id", "user_id", "operation", "idempotency_key",
	"status", "retryable", "error_code", "response",
	"created_at", "updated_at",
}

func recordRow(r Record) []driver.Value {
	return []driver.Value{
		int64(r.ID), r.UserID, r.Operation, r.IdempotencyKey,
		string(r.Status), r.Retryable, int64(r.ErrorCode), r.Response,
		r.CreatedAt, r.UpdatedAt,
	}
}

func openScriptedGormDB(t *testing.T, steps ...scriptedStep) (*gorm.DB, *scriptedDB) {
	t.Helper()
	sdb := &scriptedDB{t: t, steps: steps}
	sqlDB := sql.OpenDB(&scriptedConnector{db: sdb})
	t.Cleanup(func() { _ = sqlDB.Close() })

	gdb, err := gorm.Open(mysqldriver.New(mysqldriver.Config{
		Conn:                      sqlDB,
		SkipInitializeWithVersion: true,
	}), &gorm.Config{
		Logger:                 gormlogger.Default.LogMode(gormlogger.Silent),
		SkipDefaultTransaction: true,
	})
	require.NoError(t, err)
	return gdb, sdb
}

func TestGormStore_Begin_MySQL1062DuplicateKeyResolution(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	t.Run("MySQL 1062 resolves to ErrProcessing when concurrent winner is fresh PROCESSING", func(t *testing.T) {
		gdb, sdb := openScriptedGormDB(t,
			scriptedStep{expectSubstr: "SELECT", columns: recordColumns, rows: nil},
			scriptedStep{expectSubstr: "INSERT", err: &mysql.MySQLError{Number: 1062, Message: "Duplicate entry"}},
			scriptedStep{
				expectSubstr: "SELECT",
				columns:      recordColumns,
				rows: [][]driver.Value{recordRow(Record{
					ID: 7, UserID: "U1", Operation: "CreateGroup", IdempotencyKey: "k1",
					Status: StatusProcessing, CreatedAt: now, UpdatedAt: now,
				})},
			},
		)

		store := NewGormStore(gdb, WithClock(func() time.Time { return now }))
		rec, err := store.Begin(context.Background(), "U1", "CreateGroup", "k1")
		assert.Nil(t, rec)
		assert.ErrorIs(t, err, ErrProcessing)
		sdb.assertDrained()
	})

	t.Run("MySQL 1062 resolves to StatusSuccess replay when concurrent winner already finished", func(t *testing.T) {
		gdb, sdb := openScriptedGormDB(t,
			scriptedStep{expectSubstr: "SELECT", columns: recordColumns, rows: nil},
			scriptedStep{expectSubstr: "INSERT", err: &mysql.MySQLError{Number: 1062, Message: "Duplicate entry"}},
			scriptedStep{
				expectSubstr: "SELECT",
				columns:      recordColumns,
				rows: [][]driver.Value{recordRow(Record{
					ID: 8, UserID: "U1", Operation: "CreateGroup", IdempotencyKey: "k2",
					Status: StatusSuccess, Response: []byte(`{"group_id":"G8"}`),
					CreatedAt: now, UpdatedAt: now,
				})},
			},
		)

		store := NewGormStore(gdb, WithClock(func() time.Time { return now }))
		rec, err := store.Begin(context.Background(), "U1", "CreateGroup", "k2")
		require.NoError(t, err)
		require.NotNil(t, rec)
		assert.Equal(t, StatusSuccess, rec.Status)
		assert.JSONEq(t, `{"group_id":"G8"}`, string(rec.Response))
		sdb.assertDrained()
	})

	t.Run("gorm.ErrDuplicatedKey also resolves via retry", func(t *testing.T) {
		gdb, sdb := openScriptedGormDB(t,
			scriptedStep{expectSubstr: "SELECT", columns: recordColumns, rows: nil},
			scriptedStep{expectSubstr: "INSERT", err: gorm.ErrDuplicatedKey},
			scriptedStep{
				expectSubstr: "SELECT",
				columns:      recordColumns,
				rows: [][]driver.Value{recordRow(Record{
					ID: 9, UserID: "U1", Operation: "Register", IdempotencyKey: "k3",
					Status: StatusProcessing, CreatedAt: now, UpdatedAt: now,
				})},
			},
		)

		store := NewGormStore(gdb, WithClock(func() time.Time { return now }))
		_, err := store.Begin(context.Background(), "U1", "Register", "k3")
		assert.ErrorIs(t, err, ErrProcessing)
		sdb.assertDrained()
	})
}

func TestGormStore_Begin_StaleProcessingCASTakeover(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 1, 0, 0, time.UTC)
	staleAt := now.Add(-31 * time.Second)
	freshAt := now.Add(-10 * time.Second)

	t.Run("stale PROCESSING succeeds CAS takeover when RowsAffected == 1", func(t *testing.T) {
		gdb, sdb := openScriptedGormDB(t,
			scriptedStep{
				expectSubstr: "SELECT",
				columns:      recordColumns,
				rows: [][]driver.Value{recordRow(Record{
					ID: 42, UserID: "U1", Operation: "OpenSession", IdempotencyKey: "tok-stale",
					Status: StatusProcessing, CreatedAt: staleAt, UpdatedAt: staleAt,
				})},
			},
			scriptedStep{
				expectSubstr: "UPDATE `idempotency_record` SET `updated_at`=? WHERE id = ? AND user_id = ? AND operation = ? AND idempotency_key = ? AND status = ? AND updated_at <= ?",
				rowsAffected: 1,
				checkArgs: func(t *testing.T, args []driver.NamedValue) {
					require.Len(t, args, 7)
					assert.Equal(t, now, args[0].Value)
					assert.Equal(t, int64(42), args[1].Value)
					assert.Equal(t, "U1", args[2].Value)
					assert.Equal(t, "OpenSession", args[3].Value)
					assert.Equal(t, "tok-stale", args[4].Value)
					assert.Equal(t, string(StatusProcessing), args[5].Value)
					assert.Equal(t, now.Add(-30*time.Second), args[6].Value)
				},
			},
		)

		store := NewGormStore(gdb, WithProcessingLease(30*time.Second), WithClock(func() time.Time { return now }))
		rec, err := store.Begin(context.Background(), "U1", "OpenSession", "tok-stale")
		require.NoError(t, err)
		require.NotNil(t, rec)
		assert.Equal(t, uint(42), rec.ID)
		assert.Equal(t, StatusProcessing, rec.Status)
		assert.Equal(t, now, rec.UpdatedAt)
		sdb.assertDrained()
	})

	t.Run("stale PROCESSING returns ErrProcessing when concurrent peer wins CAS (RowsAffected == 0)", func(t *testing.T) {
		gdb, sdb := openScriptedGormDB(t,
			scriptedStep{
				expectSubstr: "SELECT",
				columns:      recordColumns,
				rows: [][]driver.Value{recordRow(Record{
					ID: 43, UserID: "U1", Operation: "OpenSession", IdempotencyKey: "tok-race",
					Status: StatusProcessing, CreatedAt: staleAt, UpdatedAt: staleAt,
				})},
			},
			scriptedStep{
				expectSubstr: "UPDATE `idempotency_record`",
				rowsAffected: 0,
			},
		)

		store := NewGormStore(gdb, WithProcessingLease(30*time.Second), WithClock(func() time.Time { return now }))
		rec, err := store.Begin(context.Background(), "U1", "OpenSession", "tok-race")
		assert.Nil(t, rec)
		assert.ErrorIs(t, err, ErrProcessing)
		sdb.assertDrained()
	})

	t.Run("fresh PROCESSING returns ErrProcessing without running UPDATE", func(t *testing.T) {
		gdb, sdb := openScriptedGormDB(t,
			scriptedStep{
				expectSubstr: "SELECT",
				columns:      recordColumns,
				rows: [][]driver.Value{recordRow(Record{
					ID: 44, UserID: "U1", Operation: "OpenSession", IdempotencyKey: "tok-fresh",
					Status: StatusProcessing, CreatedAt: freshAt, UpdatedAt: freshAt,
				})},
			},
		)

		store := NewGormStore(gdb, WithProcessingLease(30*time.Second), WithClock(func() time.Time { return now }))
		rec, err := store.Begin(context.Background(), "U1", "OpenSession", "tok-fresh")
		assert.Nil(t, rec)
		assert.ErrorIs(t, err, ErrProcessing)
		sdb.assertDrained()
	})
}

func TestExecuteJSON_GormStore_CancelledCtxStillPersistsFail(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	gdb, sdb := openScriptedGormDB(t,
		scriptedStep{expectSubstr: "SELECT", columns: recordColumns, rows: nil},
		scriptedStep{expectSubstr: "INSERT", lastInsertID: 55, rowsAffected: 1},
		scriptedStep{
			expectSubstr: "UPDATE `idempotency_record`",
			rowsAffected: 1,
			checkCtx: func(t *testing.T, ctx context.Context) {
				assert.NoError(t, ctx.Err(), "Fail persistence must run on a non-cancelled context via WithoutCancel")
			},
		},
	)

	store := NewGormStore(gdb, WithClock(func() time.Time { return now }))
	ctx, cancel := context.WithCancel(context.Background())

	_, _, err := ExecuteJSON(ctx, store, "U1", "SendMessage", "k-gorm-cancel", func(execCtx context.Context) (*sampleResponse, error) {
		cancel()
		return nil, context.Canceled
	})
	require.ErrorIs(t, err, context.Canceled)
	sdb.assertDrained()
}
