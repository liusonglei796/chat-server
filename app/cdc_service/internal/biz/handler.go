package biz

import (
	"context"
	"fmt"
	"strings"
	"time"

	"chat_server/internal/infra/logger"
	"chat_server/internal/infra/outbox"
	"github.com/go-mysql-org/go-mysql/canal"
	"github.com/go-mysql-org/go-mysql/mysql"
	"github.com/go-mysql-org/go-mysql/replication"
	"github.com/go-mysql-org/go-mysql/schema"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/zap"
)

type GTIDStore interface {
	Get(ctx context.Context) (mysql.GTIDSet, error)
	Save(ctx context.Context, set mysql.GTIDSet) error
}

type PublishFunc func(ctx context.Context, key []byte, payload []byte, headers []kgo.RecordHeader) error

type outboxColumnIndices struct {
	uuid        int
	aggregateId int
	eventType   int
	payload     int
}

type OutboxEventHandler struct {
	canal.DummyEventHandler
	gtidStore GTIDStore
	publishFn PublishFunc
	dirty     bool
}

func NewOutboxEventHandler(gtidStore GTIDStore, publishFn PublishFunc) *OutboxEventHandler {
	return &OutboxEventHandler{
		gtidStore: gtidStore,
		publishFn: publishFn,
	}
}

func (h *OutboxEventHandler) OnRow(e *canal.RowsEvent) error {
	if e.Action != canal.InsertAction {
		return nil
	}

	if e.Table == nil || e.Table.Name != "outbox" {
		return nil
	}

	if len(e.Rows) == 0 {
		return nil
	}

	cols, err := resolveOutboxColumns(e.Table)
	if err != nil {
		return err
	}

	if h.publishFn == nil {
		return fmt.Errorf("cdc publishFn is nil")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, row := range e.Rows {
		uuid := strings.TrimSpace(toString(row[cols.uuid]))
		aggregateId := strings.TrimSpace(toString(row[cols.aggregateId]))
		eventType := strings.TrimSpace(toString(row[cols.eventType]))
		payloadStr := toString(row[cols.payload])

		headers := []kgo.RecordHeader{
			{Key: outbox.EventTypeHeader, Value: []byte(eventType)},
			{Key: "event_id", Value: []byte(uuid)},
		}

		if err := h.publishFn(ctx, []byte(aggregateId), []byte(payloadStr), headers); err != nil {
			logger.FromContext(ctx).Error("cdc publish domain event to kafka failed",
				zap.String("schema", e.Table.Schema),
				zap.String("uuid", uuid),
				zap.String("event_type", eventType),
				zap.Error(err),
			)
			return fmt.Errorf("cdc publish event %s failed: %w", uuid, err)
		}

		h.dirty = true

		logger.FromContext(ctx).Info("cdc successfully forwarded outbox event",
			zap.String("schema", e.Table.Schema),
			zap.String("uuid", uuid),
			zap.String("event_type", eventType),
		)
	}

	return nil
}

func resolveOutboxColumns(table *schema.Table) (outboxColumnIndices, error) {
	cols := outboxColumnIndices{
		uuid:        -1,
		aggregateId: -1,
		eventType:   -1,
		payload:     -1,
	}
	for idx, col := range table.Columns {
		switch col.Name {
		case "uuid":
			cols.uuid = idx
		case "aggregate_id":
			cols.aggregateId = idx
		case "event_type":
			cols.eventType = idx
		case "payload":
			cols.payload = idx
		}
	}

	if cols.uuid == -1 || cols.aggregateId == -1 || cols.eventType == -1 || cols.payload == -1 {
		zap.L().Error("outbox table schema missing required columns",
			zap.String("schema", table.Schema),
			zap.String("table", table.Name),
			zap.Bool("has_uuid", cols.uuid != -1),
			zap.Bool("has_aggregate_id", cols.aggregateId != -1),
			zap.Bool("has_event_type", cols.eventType != -1),
			zap.Bool("has_payload", cols.payload != -1),
		)
		return cols, fmt.Errorf("outbox table %s.%s missing required columns", table.Schema, table.Name)
	}
	return cols, nil
}

func (h *OutboxEventHandler) OnPosSynced(header *replication.EventHeader, pos mysql.Position, set mysql.GTIDSet, force bool) error {
	if !h.dirty {
		return nil
	}
	if h.gtidStore == nil || set == nil || set.IsEmpty() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := h.gtidStore.Save(ctx, set); err != nil {
		return err
	}
	h.dirty = false
	return nil
}

func (h *OutboxEventHandler) String() string {
	return "OutboxEventHandler"
}

func toString(val any) string {
	if val == nil {
		return ""
	}
	switch v := val.(type) {
	case string:
		return v
	case []byte:
		return string(v)
	case fmt.Stringer:
		return v.String()
	default:
		return fmt.Sprintf("%v", v)
	}
}
