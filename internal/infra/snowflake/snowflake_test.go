package snowflake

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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	mysqldriver "gorm.io/driver/mysql"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

type fakeWorkerRow struct {
	machineID  int64
	instanceID string
	expiresAt  time.Time
	updatedAt  time.Time
}

type fakeWorkerDB struct {
	mu       sync.Mutex
	rows     map[int64]fakeWorkerRow
	failErr  error
	failHook func(query string) error
}

func newFakeWorkerDB() *fakeWorkerDB {
	return &fakeWorkerDB{
		rows: make(map[int64]fakeWorkerRow),
	}
}

type fakeWorkerConnector struct{ db *fakeWorkerDB }

func (c *fakeWorkerConnector) Connect(context.Context) (driver.Conn, error) {
	return &fakeWorkerConn{db: c.db}, nil
}
func (c *fakeWorkerConnector) Driver() driver.Driver { return fakeWorkerDriver{} }

type fakeWorkerDriver struct{}

func (fakeWorkerDriver) Open(string) (driver.Conn, error) { return nil, driver.ErrSkip }

type fakeWorkerConn struct{ db *fakeWorkerDB }

func (c *fakeWorkerConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *fakeWorkerConn) Close() error                        { return nil }
func (c *fakeWorkerConn) Begin() (driver.Tx, error)           { return fakeWorkerTx{}, nil }
func (c *fakeWorkerConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return fakeWorkerTx{}, nil
}

type fakeWorkerTx struct{}

func (fakeWorkerTx) Commit() error   { return nil }
func (fakeWorkerTx) Rollback() error { return nil }

type fakeWorkerRows struct {
	columns []string
	data    [][]driver.Value
	idx     int
}

func (r *fakeWorkerRows) Columns() []string { return r.columns }
func (r *fakeWorkerRows) Close() error      { return nil }
func (r *fakeWorkerRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

func toInt64(v any) int64 {
	switch val := v.(type) {
	case int64:
		return val
	case int:
		return int64(val)
	case uint64:
		return int64(val)
	default:
		return 0
	}
}

func toTimeVal(v any) time.Time {
	switch val := v.(type) {
	case time.Time:
		return val
	default:
		return time.Time{}
	}
}

func (c *fakeWorkerConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	upper := strings.ToUpper(strings.TrimSpace(query))

	c.db.mu.Lock()
	defer c.db.mu.Unlock()

	if c.db.failHook != nil {
		if err := c.db.failHook(query); err != nil {
			return nil, err
		}
	}
	if c.db.failErr != nil {
		return nil, c.db.failErr
	}

	switch {
	case strings.HasPrefix(upper, "CREATE TABLE") || strings.HasPrefix(upper, "CREATE INDEX"):
		return driver.RowsAffected(0), nil

	case strings.HasPrefix(upper, "INSERT") && strings.Contains(upper, "SNOWFLAKE_WORKER"):
		if len(args) < 4 {
			return nil, fmt.Errorf("unexpected INSERT args: %d", len(args))
		}
		machineID := toInt64(args[0].Value)
		instanceID, _ := args[1].Value.(string)
		expiresAt := toTimeVal(args[2].Value)
		updatedAt := toTimeVal(args[3].Value)

		if _, exists := c.db.rows[machineID]; exists {
			if strings.Contains(upper, "IGNORE") || strings.Contains(upper, "ON DUPLICATE KEY") {
				return driver.RowsAffected(0), nil
			}
			return nil, errors.New("duplicate machine_id")
		}
		c.db.rows[machineID] = fakeWorkerRow{
			machineID:  machineID,
			instanceID: instanceID,
			expiresAt:  expiresAt,
			updatedAt:  updatedAt,
		}
		return driver.RowsAffected(1), nil

	case strings.HasPrefix(upper, "UPDATE") && strings.Contains(upper, "SNOWFLAKE_WORKER"):
		if strings.Contains(upper, "EXPIRES_AT <=") {
			expiresAt, instanceID, updatedAt, machineID, cutoff := parseUpdateArgs(query, args)
			cur, ok := c.db.rows[machineID]
			if !ok || cur.expiresAt.After(cutoff) {
				return driver.RowsAffected(0), nil
			}
			cur.instanceID = instanceID
			cur.expiresAt = expiresAt
			cur.updatedAt = updatedAt
			c.db.rows[machineID] = cur
			return driver.RowsAffected(1), nil
		}

		expiresAt, _, updatedAt, machineID, _ := parseUpdateArgs(query, args)
		whereInstanceID, _ := args[len(args)-1].Value.(string)
		cur, ok := c.db.rows[machineID]
		if !ok || cur.instanceID != whereInstanceID {
			return driver.RowsAffected(0), nil
		}
		cur.expiresAt = expiresAt
		cur.updatedAt = updatedAt
		c.db.rows[machineID] = cur
		return driver.RowsAffected(1), nil

	case strings.HasPrefix(upper, "DELETE") && strings.Contains(upper, "SNOWFLAKE_WORKER"):
		machineID := toInt64(args[0].Value)
		instanceID, _ := args[1].Value.(string)
		cur, ok := c.db.rows[machineID]
		if !ok || cur.instanceID != instanceID {
			return driver.RowsAffected(0), nil
		}
		delete(c.db.rows, machineID)
		return driver.RowsAffected(1), nil

	default:
		return nil, fmt.Errorf("unexpected Exec query: %s", query)
	}
}

func parseUpdateArgs(query string, args []driver.NamedValue) (expiresAt time.Time, instanceID string, updatedAt time.Time, machineID int64, cutoff time.Time) {
	parts := strings.SplitN(query, "WHERE", 2)
	setClause := parts[0]
	setCols := strings.Split(setClause[strings.Index(setClause, "SET")+3:], ",")
	idx := 0
	for _, col := range setCols {
		switch {
		case strings.Contains(col, "expires_at"):
			expiresAt = toTimeVal(args[idx].Value)
		case strings.Contains(col, "instance_id"):
			instanceID, _ = args[idx].Value.(string)
		case strings.Contains(col, "updated_at"):
			updatedAt = toTimeVal(args[idx].Value)
		}
		idx++
	}
	machineID = toInt64(args[idx].Value)
	if idx+1 < len(args) {
		cutoff = toTimeVal(args[idx+1].Value)
	}
	return
}

func (c *fakeWorkerConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	upper := strings.ToUpper(strings.TrimSpace(query))

	c.db.mu.Lock()
	defer c.db.mu.Unlock()

	if c.db.failHook != nil {
		if err := c.db.failHook(query); err != nil {
			return nil, err
		}
	}
	if c.db.failErr != nil {
		return nil, c.db.failErr
	}

	switch {
	case strings.Contains(upper, "SELECT DATABASE()") || strings.Contains(upper, "SELECT SCHEMA()"):
		return &fakeWorkerRows{
			columns: []string{"DATABASE()"},
			data:    [][]driver.Value{{"chat_test"}},
		}, nil
	case strings.Contains(upper, "INFORMATION_SCHEMA.TABLES"):
		return &fakeWorkerRows{
			columns: []string{"count(*)"},
			data:    [][]driver.Value{{int64(0)}},
		}, nil
	case strings.Contains(upper, "FROM") && strings.Contains(upper, "SNOWFLAKE_WORKER"):
		ids := make([]int64, 0, len(c.db.rows))
		for id := range c.db.rows {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		data := make([][]driver.Value, 0, len(ids))
		for _, id := range ids {
			r := c.db.rows[id]
			data = append(data, []driver.Value{r.machineID, r.instanceID, r.expiresAt, r.updatedAt})
		}
		return &fakeWorkerRows{
			columns: []string{"machine_id", "instance_id", "expires_at", "updated_at"},
			data:    data,
		}, nil
	default:
		return &fakeWorkerRows{}, nil
	}
}

func openFakeWorkerGormDB(t *testing.T, fdb *fakeWorkerDB) *gorm.DB {
	t.Helper()
	sqlDB := sql.OpenDB(&fakeWorkerConnector{db: fdb})
	t.Cleanup(func() { _ = sqlDB.Close() })

	gdb, err := gorm.Open(mysqldriver.New(mysqldriver.Config{
		Conn:                      sqlDB,
		SkipInitializeWithVersion: true,
	}), &gorm.Config{
		Logger: gormlogger.Default.LogMode(gormlogger.Silent),
	})
	require.NoError(t, err)
	return gdb
}

func TestInitFromDB_EnvOverrideAndValidation(t *testing.T) {
	t.Cleanup(func() { _ = SetMachineID(1) })

	t.Run("valid SNOWFLAKE_MACHINE_ID bypasses DB lease", func(t *testing.T) {
		t.Setenv(envSnowflakeMachineID, "77")
		cleanup, err := InitFromDB(nil)
		require.NoError(t, err)
		defer cleanup()

		assert.Equal(t, int64(77), MachineID())
		id1 := GenerateIDString()
		id2 := GenerateIDString()
		assert.NotEmpty(t, id1)
		assert.NotEqual(t, id1, id2)
	})

	t.Run("out-of-range SNOWFLAKE_MACHINE_ID fails fast", func(t *testing.T) {
		t.Setenv(envSnowflakeMachineID, "1024")
		_, err := InitFromDB(nil)
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrInvalidMachineID)
	})

	t.Run("non-numeric SNOWFLAKE_MACHINE_ID fails fast", func(t *testing.T) {
		t.Setenv(envSnowflakeMachineID, "abc")
		_, err := InitFromDB(nil)
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrInvalidMachineID)
	})
}

func TestAcquireWorker_ConcurrentPodsUniqueIDsAndRelease(t *testing.T) {
	t.Cleanup(func() { _ = SetMachineID(1) })

	fdb := newFakeWorkerDB()
	const numPods = 20
	podDBs := make([]*gorm.DB, numPods)
	for i := 0; i < numPods; i++ {
		podDBs[i] = openFakeWorkerGormDB(t, fdb)
	}

	ids := make([]int64, numPods)
	releases := make([]func(), numPods)
	errs := make([]error, numPods)

	var wg sync.WaitGroup
	wg.Add(numPods)
	for i := 0; i < numPods; i++ {
		i := i
		go func() {
			defer wg.Done()
			ids[i], releases[i], errs[i] = acquireWorker(
				podDBs[i],
				WithInstanceID(fmt.Sprintf("message-service-pod-%d", i)),
				WithRenewInterval(0),
			)
		}()
	}
	wg.Wait()

	seen := make(map[int64]bool, numPods)
	for i := 0; i < numPods; i++ {
		require.NoError(t, errs[i])
		assert.False(t, seen[ids[i]], "duplicate machine ID %d assigned", ids[i])
		seen[ids[i]] = true
	}

	fdb.mu.Lock()
	assert.Len(t, fdb.rows, numPods)
	fdb.mu.Unlock()

	for _, rel := range releases {
		rel()
	}

	fdb.mu.Lock()
	assert.Empty(t, fdb.rows, "all worker slots should be released on graceful shutdown")
	fdb.mu.Unlock()
}

func TestAcquireWorker_SameInstanceReclaimAndExpiredTakeover(t *testing.T) {
	t.Cleanup(func() { _ = SetMachineID(1) })

	baseNow := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	fdb := newFakeWorkerDB()
	gdb := openFakeWorkerGormDB(t, fdb)

	id1, rel1, err := acquireWorker(
		gdb,
		WithInstanceID("user-service-0"),
		WithClock(func() time.Time { return baseNow }),
		WithLeaseTTL(10*time.Minute),
		WithRenewInterval(0),
	)
	require.NoError(t, err)
	defer rel1()

	id2, _, err := acquireWorker(
		gdb,
		WithInstanceID("user-service-0"),
		WithClock(func() time.Time { return baseNow.Add(2 * time.Minute) }),
		WithLeaseTTL(10*time.Minute),
		WithRenewInterval(0),
	)
	require.NoError(t, err)
	assert.Equal(t, id1, id2)

	fdb.mu.Lock()
	for slot := int64(0); slot < TotalWorkerSlots; slot++ {
		fdb.rows[slot] = fakeWorkerRow{
			machineID:  slot,
			instanceID: fmt.Sprintf("active-pod-%d", slot),
			expiresAt:  baseNow.Add(10*time.Minute + time.Duration(slot)*time.Second),
			updatedAt:  baseNow,
		}
	}
	fdb.mu.Unlock()

	_, _, err = acquireWorker(
		gdb,
		WithInstanceID("overflow-pod"),
		WithClock(func() time.Time { return baseNow.Add(5 * time.Minute) }),
		WithRenewInterval(0),
	)
	require.ErrorIs(t, err, ErrNoAvailableMachineID)

	takeoverTime := baseNow.Add(10*time.Minute + 500*time.Millisecond)
	reclaimedID, relReclaimed, err := acquireWorker(
		gdb,
		WithInstanceID("overflow-pod"),
		WithClock(func() time.Time { return takeoverTime }),
		WithLeaseTTL(10*time.Minute),
		WithRenewInterval(0),
	)
	require.NoError(t, err)
	assert.Equal(t, int64(0), reclaimedID)

	fdb.mu.Lock()
	assert.Equal(t, "overflow-pod", fdb.rows[0].instanceID)
	fdb.mu.Unlock()
	relReclaimed()
	fdb.mu.Lock()
	_, stillExists := fdb.rows[0]
	assert.False(t, stillExists)
	fdb.mu.Unlock()
}

func TestInitFromDB_LeaseRenewalAndSetMachineID(t *testing.T) {
	t.Cleanup(func() { _ = SetMachineID(1) })
	t.Setenv(envSnowflakeMachineID, "")

	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	fdb := newFakeWorkerDB()
	gdb := openFakeWorkerGormDB(t, fdb)

	release, err := InitFromDB(
		gdb,
		WithInstanceID("group-service-pod-a"),
		WithClock(clock),
		WithLeaseTTL(5*time.Minute),
		WithRenewInterval(15*time.Millisecond),
	)
	require.NoError(t, err)
	assigned := MachineID()
	assert.GreaterOrEqual(t, assigned, int64(0))
	assert.LessOrEqual(t, assigned, int64(MaxMachineID))

	id := GenerateIDString()
	assert.NotEmpty(t, id)

	advance(1 * time.Minute)
	require.Eventually(t, func() bool {
		fdb.mu.Lock()
		defer fdb.mu.Unlock()
		row, ok := fdb.rows[assigned]
		return ok && row.expiresAt.After(time.Date(2026, 12, 9, 10, 5, 0, 0, time.UTC))
	}, time.Second, 10*time.Millisecond, "expected background ticker to extend lease expires_at")

	release()
	fdb.mu.Lock()
	_, ok := fdb.rows[assigned]
	assert.False(t, ok)
	fdb.mu.Unlock()
}
