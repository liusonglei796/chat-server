package biz

import (
	"context"
	"fmt"

	"github.com/go-mysql-org/go-mysql/canal"
	"github.com/go-mysql-org/go-mysql/mysql"
	"go.uber.org/zap"

	"chat_server/internal/infra/logger"
)

type SyncerConfig struct {
	Addr              string
	User              string
	Password          string
	ServerID          uint32
	IncludeTableRegex []string
	GTIDStore         GTIDStore
	PublishFn         PublishFunc
}

type CDCSyncer struct {
	canal     *canal.Canal
	gtidStore GTIDStore
	handler   *OutboxEventHandler
}

const DefaultOutboxTableRegex = `^chat_.*\.outbox$`

func buildCanalConfig(cfg SyncerConfig) *canal.Config {
	canalCfg := canal.NewDefaultConfig()
	canalCfg.Addr = cfg.Addr
	canalCfg.User = cfg.User
	canalCfg.Password = cfg.Password
	canalCfg.Flavor = "mysql"
	if cfg.ServerID != 0 {
		canalCfg.ServerID = cfg.ServerID
	} else {
		canalCfg.ServerID = 1001
	}

	canalCfg.Dump.ExecutionPath = ""

	if len(cfg.IncludeTableRegex) > 0 {
		canalCfg.IncludeTableRegex = cfg.IncludeTableRegex
	} else {
		canalCfg.IncludeTableRegex = []string{DefaultOutboxTableRegex}
	}
	return canalCfg
}

func NewCDCSyncer(cfg SyncerConfig) (*CDCSyncer, error) {
	canalCfg := buildCanalConfig(cfg)

	c, err := canal.NewCanal(canalCfg)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize canal: %w", err)
	}

	handler := NewOutboxEventHandler(cfg.GTIDStore, cfg.PublishFn)
	c.SetEventHandler(handler)

	return &CDCSyncer{
		canal:     c,
		gtidStore: cfg.GTIDStore,
		handler:   handler,
	}, nil
}

func (s *CDCSyncer) Start(ctx context.Context) error {
	var startGTID mysql.GTIDSet

	if s.gtidStore != nil {
		set, err := s.gtidStore.Get(ctx)
		if err != nil {
			logger.FromContext(ctx).Warn("failed to get gtid from store, falling back to master gtid", zap.Error(err))
		} else {
			startGTID = set
		}
	}

	if startGTID == nil || startGTID.IsEmpty() {
		masterGTID, err := s.canal.GetMasterGTIDSet()
		if err != nil {
			return fmt.Errorf("failed to fetch current master GTID set: %w", err)
		}
		startGTID = masterGTID
		logger.FromContext(ctx).Info("starting CDC syncer from current master GTID set",
			zap.String("gtid", startGTID.String()),
		)
		if s.gtidStore != nil {
			_ = s.gtidStore.Save(ctx, startGTID)
		}
	} else {
		logger.FromContext(ctx).Info("resuming CDC syncer from saved GTID set",
			zap.String("gtid", startGTID.String()),
		)
	}

	errChan := make(chan error, 1)
	go func() {
		if err := s.canal.StartFromGTID(startGTID); err != nil {
			errChan <- err
		}
	}()

	select {
	case <-ctx.Done():
		logger.FromContext(ctx).Info("closing CDC syncer gracefully...")
		s.canal.Close()
		return nil
	case err := <-errChan:
		return fmt.Errorf("canal runtime error: %w", err)
	}
}

func (s *CDCSyncer) Close() {
	if s.canal != nil {
		s.canal.Close()
	}
}
