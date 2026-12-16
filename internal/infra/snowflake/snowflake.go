package snowflake

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/snowflake"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"chat_server/internal/infra/config"
	"chat_server/internal/infra/database"
)

const (
	MaxMachineID     = 1023
	TotalWorkerSlots = MaxMachineID + 1

	DefaultWorkerLease         = 30 * time.Minute
	DefaultWorkerRenewInterval = 5 * time.Minute

	envSnowflakeMachineID = "SNOWFLAKE_MACHINE_ID"
	maxClaimAttempts      = TotalWorkerSlots
)

var (
	ErrInvalidMachineID     = errors.New("snowflake machine ID must be between 0 and 1023")
	ErrNoAvailableMachineID = errors.New("all 1024 snowflake machine IDs are currently leased")
)

type WorkerNode struct {
	MachineID  int64     `gorm:"column:machine_id;primaryKey;autoIncrement:false"`
	InstanceID string    `gorm:"column:instance_id;type:varchar(128);not null;index:idx_snowflake_worker_instance"`
	ExpiresAt  time.Time `gorm:"column:expires_at;not null;index:idx_snowflake_worker_expires"`
	UpdatedAt  time.Time `gorm:"column:updated_at;not null"`
}

func (WorkerNode) TableName() string {
	return "snowflake_worker"
}

var (
	nodeMu          sync.RWMutex
	activeNode      *snowflake.Node
	activeMachineID int64 = -1
)

func SetMachineID(machineID int64) error {
	if machineID < 0 || machineID > MaxMachineID {
		return fmt.Errorf("%w: got %d", ErrInvalidMachineID, machineID)
	}
	node, err := snowflake.NewNode(machineID)
	if err != nil {
		return fmt.Errorf("failed to initialize snowflake node %d: %w", machineID, err)
	}
	nodeMu.Lock()
	activeNode = node
	activeMachineID = machineID
	nodeMu.Unlock()
	zap.L().Info("Snowflake node initialized", zap.Int64("machineID", machineID))
	return nil
}

func MachineID() int64 {
	nodeMu.RLock()
	defer nodeMu.RUnlock()
	return activeMachineID
}

func initDefaultNode() *snowflake.Node {
	nodeMu.Lock()
	defer nodeMu.Unlock()
	if activeNode != nil {
		return activeNode
	}
	machineID := config.GetConfig().SnowflakeConfig.MachineID
	if machineID < 0 || machineID > MaxMachineID {
		machineID = 1
		zap.L().Warn("Invalid MachineID in config, using default value 1")
	}
	node, err := snowflake.NewNode(machineID)
	if err != nil {
		zap.L().Fatal("Failed to initialize snowflake node", zap.Error(err))
	}
	activeNode = node
	activeMachineID = machineID
	zap.L().Info("Snowflake node initialized", zap.Int64("machineID", machineID))
	return node
}

func GenerateIDString() string {
	nodeMu.RLock()
	n := activeNode
	nodeMu.RUnlock()
	if n == nil {
		n = initDefaultNode()
	}
	return n.Generate().String()
}

type workerConfig struct {
	instanceID    string
	leaseTTL      time.Duration
	renewInterval time.Duration
	now           func() time.Time
}

type WorkerOption func(*workerConfig)

func WithInstanceID(id string) WorkerOption {
	return func(c *workerConfig) {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			c.instanceID = trimmed
		}
	}
}

func WithLeaseTTL(ttl time.Duration) WorkerOption {
	return func(c *workerConfig) {
		if ttl > 0 {
			c.leaseTTL = ttl
		}
	}
}

func WithRenewInterval(interval time.Duration) WorkerOption {
	return func(c *workerConfig) {
		c.renewInterval = interval
	}
}

func WithClock(now func() time.Time) WorkerOption {
	return func(c *workerConfig) {
		if now != nil {
			c.now = now
		}
	}
}

func resolveInstanceID() string {
	for _, key := range []string{"POD_NAME", "HOSTNAME"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	if host, err := os.Hostname(); err == nil && strings.TrimSpace(host) != "" {
		return strings.TrimSpace(host)
	}
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return "worker-" + hex.EncodeToString(buf[:])
	}
	return fmt.Sprintf("worker-%d", time.Now().UnixNano())
}

func hashSlotOffset(instanceID string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(instanceID))
	return int(h.Sum32() % TotalWorkerSlots)
}

func defaultWorkerConfig(opts []WorkerOption) workerConfig {
	cfg := workerConfig{
		instanceID:    resolveInstanceID(),
		leaseTTL:      DefaultWorkerLease,
		renewInterval: DefaultWorkerRenewInterval,
		now:           time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if len(cfg.instanceID) > 128 {
		cfg.instanceID = cfg.instanceID[:128]
	}
	return cfg
}

func InitFromDB(db *gorm.DB, opts ...WorkerOption) (func(), error) {
	if raw := strings.TrimSpace(os.Getenv(envSnowflakeMachineID)); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid %s=%q: %v", ErrInvalidMachineID, envSnowflakeMachineID, raw, err)
		}
		if err := SetMachineID(id); err != nil {
			return nil, err
		}
		return func() {}, nil
	}

	id, release, err := acquireWorker(db, opts...)
	if err != nil {
		return nil, err
	}
	if err := SetMachineID(id); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

func acquireWorker(db *gorm.DB, opts ...WorkerOption) (int64, func(), error) {
	if db == nil {
		return 0, nil, errors.New("snowflake worker allocator requires non-nil gorm db")
	}
	if err := database.AutoMigrate(db, &WorkerNode{}); err != nil {
		return 0, nil, fmt.Errorf("auto-migrate snowflake_worker failed: %w", err)
	}

	cfg := defaultWorkerConfig(opts)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	machineID, err := claimSlot(ctx, db, cfg)
	if err != nil {
		return 0, nil, err
	}

	stopCh := make(chan struct{})
	var wg sync.WaitGroup
	if cfg.renewInterval > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ticker := time.NewTicker(cfg.renewInterval)
			defer ticker.Stop()
			for {
				select {
				case <-stopCh:
					return
				case <-ticker.C:
					now := cfg.now()
					renewCtx, renewCancel := context.WithTimeout(context.Background(), 3*time.Second)
					res := db.WithContext(renewCtx).Model(&WorkerNode{}).
						Where("machine_id = ? AND instance_id = ?", machineID, cfg.instanceID).
						Updates(map[string]any{
							"expires_at": now.Add(cfg.leaseTTL),
							"updated_at": now,
						})
					renewCancel()
					if res.Error != nil {
						zap.L().Warn("Failed to renew snowflake worker lease",
							zap.Int64("machineID", machineID),
							zap.String("instanceID", cfg.instanceID),
							zap.Error(res.Error),
						)
					}
				}
			}
		}()
	}

	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			close(stopCh)
			wg.Wait()
			relCtx, relCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer relCancel()
			if err := db.WithContext(relCtx).
				Where("machine_id = ? AND instance_id = ?", machineID, cfg.instanceID).
				Delete(&WorkerNode{}).Error; err != nil {
				zap.L().Warn("Failed to release snowflake worker lease",
					zap.Int64("machineID", machineID),
					zap.String("instanceID", cfg.instanceID),
					zap.Error(err),
				)
			}
		})
	}

	return machineID, release, nil
}

func claimSlot(ctx context.Context, db *gorm.DB, cfg workerConfig) (int64, error) {
	startOffset := hashSlotOffset(cfg.instanceID)

	for attempt := 0; attempt < maxClaimAttempts; attempt++ {
		now := cfg.now()

		var workers []WorkerNode
		if err := db.WithContext(ctx).Order("machine_id ASC").Find(&workers).Error; err != nil {
			return 0, fmt.Errorf("query snowflake_worker failed: %w", err)
		}

		var occupied [TotalWorkerSlots]*WorkerNode
		var existing *WorkerNode
		var oldestExpired *WorkerNode

		for i := range workers {
			w := &workers[i]
			if w.MachineID < 0 || w.MachineID > MaxMachineID {
				continue
			}
			occupied[w.MachineID] = w
			if w.InstanceID == cfg.instanceID {
				existing = w
			}
			if !w.ExpiresAt.After(now) {
				if oldestExpired == nil || w.ExpiresAt.Before(oldestExpired.ExpiresAt) {
					oldestExpired = w
				}
			}
		}

		if existing != nil {
			res := db.WithContext(ctx).Model(&WorkerNode{}).
				Where("machine_id = ? AND instance_id = ?", existing.MachineID, cfg.instanceID).
				Updates(map[string]any{
					"expires_at": now.Add(cfg.leaseTTL),
					"updated_at": now,
				})
			if res.Error != nil {
				return 0, fmt.Errorf("renew existing snowflake_worker failed: %w", res.Error)
			}
			if res.RowsAffected > 0 {
				return existing.MachineID, nil
			}
			continue
		}

		freeSlot := int64(-1)
		for i := 0; i < TotalWorkerSlots; i++ {
			candidate := (startOffset + i) % TotalWorkerSlots
			if occupied[candidate] == nil {
				freeSlot = int64(candidate)
				break
			}
		}

		if freeSlot >= 0 {
			entry := WorkerNode{
				MachineID:  freeSlot,
				InstanceID: cfg.instanceID,
				ExpiresAt:  now.Add(cfg.leaseTTL),
				UpdatedAt:  now,
			}
			res := db.WithContext(ctx).
				Clauses(clause.OnConflict{
					Columns:   []clause.Column{{Name: "machine_id"}},
					DoNothing: true,
				}).
				Create(&entry)
			if res.Error != nil {
				return 0, fmt.Errorf("claim free snowflake_worker %d failed: %w", freeSlot, res.Error)
			}
			if res.RowsAffected > 0 {
				return freeSlot, nil
			}
			continue
		}

		if oldestExpired == nil {
			return 0, ErrNoAvailableMachineID
		}

		res := db.WithContext(ctx).Model(&WorkerNode{}).
			Where("machine_id = ? AND expires_at <= ?", oldestExpired.MachineID, now).
			Updates(map[string]any{
				"instance_id": cfg.instanceID,
				"expires_at":  now.Add(cfg.leaseTTL),
				"updated_at":  now,
			})
		if res.Error != nil {
			return 0, fmt.Errorf("takeover expired snowflake_worker %d failed: %w", oldestExpired.MachineID, res.Error)
		}
		if res.RowsAffected > 0 {
			return oldestExpired.MachineID, nil
		}
	}

	return 0, fmt.Errorf("exhausted %d attempts claiming snowflake machine ID: %w", maxClaimAttempts, ErrNoAvailableMachineID)
}
