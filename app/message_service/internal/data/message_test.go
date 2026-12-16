package data

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	mysqldriver "gorm.io/driver/mysql"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"chat_server/internal/infra/database"
)

type fakeSeqDB struct {
	mu                sync.Mutex
	messagesMaxSeq    map[string]int64
	sessionSeq        map[string]int64
	updateCalls       int
	maxSeqSelectCalls int
	insertCalls       int
	failSubstr        string
	failErr           error
	coldStartHook     func()
	nextConnID        atomic.Int64
}

func newFakeSeqDB(initialMessagesMaxSeq map[string]int64) *fakeSeqDB {
	msgs := make(map[string]int64, len(initialMessagesMaxSeq))
	for k, v := range initialMessagesMaxSeq {
		msgs[k] = v
	}
	return &fakeSeqDB{
		messagesMaxSeq: msgs,
		sessionSeq:     make(map[string]int64),
	}
}

type fakeSeqConnector struct{ db *fakeSeqDB }

func (c *fakeSeqConnector) Connect(context.Context) (driver.Conn, error) {
	return &fakeSeqConn{
		db:     c.db,
		connID: c.db.nextConnID.Add(1),
	}, nil
}

func (c *fakeSeqConnector) Driver() driver.Driver { return fakeSeqDriver{} }

type fakeSeqDriver struct{}

func (fakeSeqDriver) Open(string) (driver.Conn, error) { return nil, driver.ErrSkip }

type fakeSeqConn struct {
	db           *fakeSeqDB
	connID       int64
	lastInsertID int64
}

func (c *fakeSeqConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *fakeSeqConn) Close() error                        { return nil }
func (c *fakeSeqConn) Begin() (driver.Tx, error)           { return fakeSeqTx{}, nil }
func (c *fakeSeqConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return fakeSeqTx{}, nil
}

type fakeSeqTx struct{}

func (fakeSeqTx) Commit() error   { return nil }
func (fakeSeqTx) Rollback() error { return nil }

type fakeSeqResult struct {
	rowsAffected int64
}

func (r fakeSeqResult) LastInsertId() (int64, error) { return 0, nil }
func (r fakeSeqResult) RowsAffected() (int64, error) { return r.rowsAffected, nil }

type fakeSeqRows struct {
	columns []string
	rows    [][]driver.Value
	pos     int
}

func (r *fakeSeqRows) Columns() []string { return r.columns }
func (r *fakeSeqRows) Close() error      { return nil }
func (r *fakeSeqRows) Next(dest []driver.Value) error {
	if r.pos >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.pos])
	r.pos++
	return nil
}

func (c *fakeSeqConn) checkFail(query string) error {
	c.db.mu.Lock()
	defer c.db.mu.Unlock()
	if c.db.failSubstr != "" && strings.Contains(strings.ToUpper(query), strings.ToUpper(c.db.failSubstr)) {
		return c.db.failErr
	}
	return nil
}

func (c *fakeSeqConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if err := c.checkFail(query); err != nil {
		return nil, err
	}
	upper := strings.ToUpper(strings.TrimSpace(query))

	if strings.HasPrefix(upper, "UPDATE SESSION_SEQ") && strings.Contains(upper, "LAST_INSERT_ID") {
		sid := args[0].Value.(string)
		c.db.mu.Lock()
		c.db.updateCalls++
		cur, ok := c.db.sessionSeq[sid]
		if !ok {
			c.db.mu.Unlock()
			return fakeSeqResult{rowsAffected: 0}, nil
		}
		cur++
		c.db.sessionSeq[sid] = cur
		c.db.mu.Unlock()
		c.lastInsertID = cur
		return fakeSeqResult{rowsAffected: 1}, nil
	}

	if strings.HasPrefix(upper, "INSERT INTO SESSION_SEQ") && strings.Contains(upper, "ON DUPLICATE KEY UPDATE") {
		sid := args[0].Value.(string)
		initSeq := args[1].Value.(int64)
		c.db.mu.Lock()
		c.db.insertCalls++
		if cur, exists := c.db.sessionSeq[sid]; exists {
			cur++
			c.db.sessionSeq[sid] = cur
			c.db.mu.Unlock()
			c.lastInsertID = cur
			return fakeSeqResult{rowsAffected: 2}, nil
		}
		c.db.sessionSeq[sid] = initSeq
		c.db.mu.Unlock()
		c.lastInsertID = initSeq
		return fakeSeqResult{rowsAffected: 1}, nil
	}

	return nil, fmt.Errorf("unexpected ExecContext SQL: %s", query)
}

func (c *fakeSeqConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if err := c.checkFail(query); err != nil {
		return nil, err
	}
	upper := strings.ToUpper(strings.TrimSpace(query))

	if upper == "SELECT LAST_INSERT_ID()" {
		return &fakeSeqRows{
			columns: []string{"LAST_INSERT_ID()"},
			rows:    [][]driver.Value{{c.lastInsertID}},
		}, nil
	}

	if strings.Contains(upper, "COALESCE(MAX(SEQ_ID), 0)") && strings.Contains(upper, "FROM MESSAGE") {
		sid := args[0].Value.(string)
		c.db.mu.Lock()
		c.db.maxSeqSelectCalls++
		maxSeq := c.db.messagesMaxSeq[sid]
		hook := c.db.coldStartHook
		c.db.mu.Unlock()
		if hook != nil {
			hook()
		}
		return &fakeSeqRows{
			columns: []string{"max_seq"},
			rows:    [][]driver.Value{{maxSeq}},
		}, nil
	}

	if strings.HasPrefix(upper, "UPDATE SESSION_SEQ") && strings.Contains(upper, "RETURNING LAST_SEQ") {
		sid := args[1].Value.(string)
		c.db.mu.Lock()
		c.db.updateCalls++
		cur, ok := c.db.sessionSeq[sid]
		if !ok {
			c.db.mu.Unlock()
			return &fakeSeqRows{columns: []string{"last_seq"}, rows: nil}, nil
		}
		cur++
		c.db.sessionSeq[sid] = cur
		c.db.mu.Unlock()
		return &fakeSeqRows{
			columns: []string{"last_seq"},
			rows:    [][]driver.Value{{cur}},
		}, nil
	}

	if strings.HasPrefix(upper, "INSERT INTO SESSION_SEQ") && strings.Contains(upper, "ON CONFLICT(SESSION_ID)") {
		sid := args[0].Value.(string)
		initSeq := args[1].Value.(int64)
		c.db.mu.Lock()
		c.db.insertCalls++
		var out int64
		if cur, exists := c.db.sessionSeq[sid]; exists {
			cur++
			c.db.sessionSeq[sid] = cur
			out = cur
		} else {
			c.db.sessionSeq[sid] = initSeq
			out = initSeq
		}
		c.db.mu.Unlock()
		return &fakeSeqRows{
			columns: []string{"last_seq"},
			rows:    [][]driver.Value{{out}},
		}, nil
	}

	return nil, fmt.Errorf("unexpected QueryContext SQL: %s", query)
}

type sqliteNamedDialector struct {
	gorm.Dialector
}

func (sqliteNamedDialector) Name() string { return "sqlite" }

func openFakeSeqGormDB(t *testing.T, fdb *fakeSeqDB, sqliteDialect bool) *gorm.DB {
	t.Helper()
	sqlDB := sql.OpenDB(&fakeSeqConnector{db: fdb})
	sqlDB.SetMaxOpenConns(32)
	sqlDB.SetMaxIdleConns(32)
	t.Cleanup(func() { _ = sqlDB.Close() })

	var dial gorm.Dialector = mysqldriver.New(mysqldriver.Config{
		Conn:                      sqlDB,
		SkipInitializeWithVersion: true,
	})
	if sqliteDialect {
		dial = sqliteNamedDialector{Dialector: dial}
	}

	gdb, err := gorm.Open(dial, &gorm.Config{
		Logger:                 gormlogger.Default.LogMode(gormlogger.Silent),
		SkipDefaultTransaction: true,
	})
	require.NoError(t, err)
	return gdb
}

func TestMessageStore_NextSeq_ColdStartAndSequential(t *testing.T) {
	ctx := context.Background()

	t.Run("cold start from empty session and sequential fast path", func(t *testing.T) {
		fdb := newFakeSeqDB(nil)
		store := NewMessageStore(NewDataFromDB(openFakeSeqGormDB(t, fdb, false)))

		for want := int64(1); want <= 5; want++ {
			got, err := store.NextSeq(ctx, "P_U1_U2")
			require.NoError(t, err)
			assert.Equal(t, want, got)
		}

		assert.Equal(t, 1, fdb.maxSeqSelectCalls)
		assert.Equal(t, 1, fdb.insertCalls)
		assert.Equal(t, 5, fdb.updateCalls)
	})

	t.Run("cold start calibrates from existing messages max seq_id", func(t *testing.T) {
		fdb := newFakeSeqDB(map[string]int64{
			"P_U10_U20": 50,
			"G_9001":    120,
		})
		store := NewMessageStore(NewDataFromDB(openFakeSeqGormDB(t, fdb, false)))

		seq1, err := store.NextSeq(ctx, "P_U10_U20")
		require.NoError(t, err)
		assert.Equal(t, int64(51), seq1)

		seq2, err := store.NextSeq(ctx, "P_U10_U20")
		require.NoError(t, err)
		assert.Equal(t, int64(52), seq2)

		gSeq1, err := store.NextSeq(ctx, "G_9001")
		require.NoError(t, err)
		assert.Equal(t, int64(121), gSeq1)

		gSeq2, err := store.NextSeq(ctx, "G_9001")
		require.NoError(t, err)
		assert.Equal(t, int64(122), gSeq2)

		assert.Equal(t, 2, fdb.maxSeqSelectCalls)
		assert.Equal(t, 2, fdb.insertCalls)
	})

	t.Run("reuses existing transaction connection from context", func(t *testing.T) {
		fdb := newFakeSeqDB(map[string]int64{"P_TX_1": 10})
		gdb := openFakeSeqGormDB(t, fdb, false)
		store := NewMessageStore(NewDataFromDB(gdb))

		var s1, s2 int64
		err := database.ExecTx(ctx, gdb, func(txCtx context.Context) error {
			var err error
			s1, err = store.NextSeq(txCtx, "P_TX_1")
			if err != nil {
				return err
			}
			s2, err = store.NextSeq(txCtx, "P_TX_1")
			return err
		})
		require.NoError(t, err)
		assert.Equal(t, int64(11), s1)
		assert.Equal(t, int64(12), s2)
	})
}

func TestMessageStore_NextSeq_ConcurrentIncrementsAndColdStartRace(t *testing.T) {
	ctx := context.Background()

	t.Run("concurrent cold-start racers produce contiguous unique seqs with no duplicates", func(t *testing.T) {
		const workers = 24
		const baseSeq int64 = 100

		fdb := newFakeSeqDB(map[string]int64{"P_RACE_1": baseSeq})

		var arrived atomic.Int32
		release := make(chan struct{})
		fdb.coldStartHook = func() {
			if arrived.Add(1) == workers {
				close(release)
			}
			<-release
		}

		store := NewMessageStore(NewDataFromDB(openFakeSeqGormDB(t, fdb, false)))

		results := make([]int64, workers)
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				results[idx], errs[idx] = store.NextSeq(ctx, "P_RACE_1")
			}(i)
		}
		wg.Wait()

		for i, err := range errs {
			require.NoError(t, err, "worker %d failed", i)
		}
		sort.Slice(results, func(i, j int) bool { return results[i] < results[j] })
		for i := 0; i < workers; i++ {
			assert.Equal(t, baseSeq+int64(i+1), results[i])
		}
		assert.Equal(t, workers, fdb.insertCalls)
	})

	t.Run("concurrent warm fast-path increments across multiple connections", func(t *testing.T) {
		const goroutines = 16
		const perGoroutine = 10
		const total = goroutines * perGoroutine

		fdb := newFakeSeqDB(nil)
		store := NewMessageStore(NewDataFromDB(openFakeSeqGormDB(t, fdb, false)))

		first, err := store.NextSeq(ctx, "G_HOT")
		require.NoError(t, err)
		assert.Equal(t, int64(1), first)

		var mu sync.Mutex
		seqs := make([]int64, 0, total)
		var wg sync.WaitGroup
		for g := 0; g < goroutines; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < perGoroutine; i++ {
					seq, callErr := store.NextSeq(ctx, "G_HOT")
					require.NoError(t, callErr)
					mu.Lock()
					seqs = append(seqs, seq)
					mu.Unlock()
				}
			}()
		}
		wg.Wait()

		require.Len(t, seqs, total)
		sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
		for i := 0; i < total; i++ {
			assert.Equal(t, int64(i+2), seqs[i])
		}
	})
}

func TestMessageStore_NextSeq_SQLiteDialect(t *testing.T) {
	ctx := context.Background()
	fdb := newFakeSeqDB(map[string]int64{"P_SQLITE_1": 7})
	store := NewMessageStore(NewDataFromDB(openFakeSeqGormDB(t, fdb, true)))

	s1, err := store.NextSeq(ctx, "P_SQLITE_1")
	require.NoError(t, err)
	assert.Equal(t, int64(8), s1)

	s2, err := store.NextSeq(ctx, "P_SQLITE_1")
	require.NoError(t, err)
	assert.Equal(t, int64(9), s2)

	assert.Equal(t, 1, fdb.maxSeqSelectCalls)
	assert.Equal(t, 1, fdb.insertCalls)
	assert.Equal(t, 2, fdb.updateCalls)
}

func TestMessageStore_NextSeq_Errors(t *testing.T) {
	ctx := context.Background()

	t.Run("empty session_id rejected", func(t *testing.T) {
		store := NewMessageStore(nil)
		_, err := store.NextSeq(ctx, "")
		assert.Error(t, err)
	})

	t.Run("nil gorm db returns error", func(t *testing.T) {
		store := NewMessageStore(nil)
		_, err := store.NextSeq(ctx, "P_U1_U2")
		assert.Error(t, err)
	})

	t.Run("sql execution error propagated", func(t *testing.T) {
		fdb := newFakeSeqDB(nil)
		fdb.failSubstr = "UPDATE SESSION_SEQ"
		fdb.failErr = errors.New("lock wait timeout")
		store := NewMessageStore(NewDataFromDB(openFakeSeqGormDB(t, fdb, false)))

		_, err := store.NextSeq(ctx, "P_U1_U2")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "生成会话SeqID")
	})
}
