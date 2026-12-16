package outbox

import (
	"context"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"chat_server/internal/infra/snowflake"
)

func RecordOutboxEvent(ctx context.Context, db *gorm.DB, aggregateId, eventType string, payload []byte) error {
	aggregateId = strings.TrimSpace(aggregateId)
	eventType = strings.TrimSpace(eventType)
	if aggregateId == "" {
		return fmt.Errorf("outbox aggregate_id is required")
	}
	if eventType == "" {
		return fmt.Errorf("outbox event_type is required")
	}
	o := Outbox{
		Uuid:        fmt.Sprintf("O%s", snowflake.GenerateIDString()),
		AggregateId: aggregateId,
		EventType:   eventType,
		Payload:     string(payload),
		CreatedAt:   time.Now(),
	}
	return db.WithContext(ctx).Create(&o).Error
}
