package data

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-mysql-org/go-mysql/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"chat_server/app/cdc_service/internal/biz"
	"chat_server/internal/infra/database"
)

var _ biz.GTIDStore = (*MySQLGTIDStore)(nil)

const (
	defaultCheckpointName = "outbox"
)

type CDCCheckpointPO struct {
	Name      string    `gorm:"column:name;primaryKey;type:varchar(64)"`
	GTIDSet   string    `gorm:"column:gtid_set;type:text;not null"`
	UpdatedAt time.Time `gorm:"column:updated_at;type:datetime;not null"`
}

func (CDCCheckpointPO) TableName() string {
	return "cdc_checkpoint"
}

type MySQLGTIDStore struct {
	db     *gorm.DB
	name   string
	flavor string
}

func NewMySQLGTIDStore(db *gorm.DB, name string) (*MySQLGTIDStore, error) {
	if db == nil {
		return nil, fmt.Errorf("mysql gtid store requires non-nil db")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = defaultCheckpointName
	}
	if err := database.AutoMigrate(db, &CDCCheckpointPO{}); err != nil {
		return nil, fmt.Errorf("auto migrate cdc_checkpoint failed: %w", err)
	}
	return &MySQLGTIDStore{
		db:     db,
		name:   name,
		flavor: "mysql",
	}, nil
}

func (s *MySQLGTIDStore) Get(ctx context.Context) (mysql.GTIDSet, error) {
	var po CDCCheckpointPO
	err := s.db.WithContext(ctx).Where("name = ?", s.name).First(&po).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("read gtid from mysql failed: %w", err)
	}

	if po.GTIDSet == "" {
		return nil, nil
	}

	gtidSet, err := mysql.ParseGTIDSet(s.flavor, po.GTIDSet)
	if err != nil {
		return nil, fmt.Errorf("invalid gtid set in mysql (%s): %w", po.GTIDSet, err)
	}

	return gtidSet, nil
}

func (s *MySQLGTIDStore) Save(ctx context.Context, set mysql.GTIDSet) error {
	if set == nil || set.IsEmpty() {
		return nil
	}
	po := CDCCheckpointPO{
		Name:      s.name,
		GTIDSet:   set.String(),
		UpdatedAt: time.Now(),
	}
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "name"}},
		DoUpdates: clause.AssignmentColumns([]string{"gtid_set", "updated_at"}),
	}).Create(&po).Error
	if err != nil {
		return fmt.Errorf("save gtid set to mysql failed: %w", err)
	}
	return nil
}
