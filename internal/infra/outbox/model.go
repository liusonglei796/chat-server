package outbox

import "time"

type Outbox struct {
	Uuid        string    `gorm:"column:uuid;primaryKey;type:char(20);comment:事件ID"`
	AggregateId string    `gorm:"column:aggregate_id;type:varchar(64);not null;index;comment:业务聚合根ID"`
	EventType   string    `gorm:"column:event_type;type:varchar(50);not null;index;comment:事件类型"`
	Payload     string    `gorm:"column:payload;type:text;not null;comment:事件JSON负载"`
	CreatedAt   time.Time `gorm:"column:created_at;not null;comment:创建时间"`
}

func (Outbox) TableName() string {
	return "outbox"
}
