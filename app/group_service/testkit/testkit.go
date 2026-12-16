package testkit

import (
	"gorm.io/gorm"

	"chat_server/app/group_service/internal/biz"
	"chat_server/app/group_service/internal/data"
	"chat_server/internal/infra/idempotency"
)

type (
	Data                   = data.Data
	Transaction            = biz.Transaction
	EventRecorder          = biz.EventRecorder
	GroupStore             = biz.GroupStore
	GroupMemberStore       = biz.GroupMemberStore
	GroupApplyStore        = biz.GroupApplyStore
	GroupUsecase           = biz.GroupUsecase
	GroupInfo              = biz.GroupInfo
	GroupMember            = biz.GroupMember
	GroupApply             = biz.GroupApply
	GroupInfoPO            = data.GroupInfoPO
	GroupMemberPO          = data.GroupMemberPO
	GroupApplyPO           = data.GroupApplyPO
	CreateGroupRequest     = biz.CreateGroupRequest
	UpdateGroupInfoRequest = biz.UpdateGroupInfoRequest
	ApplyGroupRequest      = biz.ApplyGroupRequest
)

type Harness struct {
	Data        *Data
	GroupStore  GroupStore
	MemberStore GroupMemberStore
	ApplyStore  GroupApplyStore
	Usecase     *GroupUsecase
}

func AutoMigrate(db *gorm.DB) error {
	return data.AutoMigrate(db)
}

func NewDataFromDB(db *gorm.DB) *Data {
	return data.NewDataFromDB(db)
}

func NewTransaction(d *Data) Transaction {
	return data.NewTransaction(d)
}

func NewEventRecorder(d *Data) EventRecorder {
	return data.NewEventRecorder(d)
}

func NewIdempotencyStore(d *Data) idempotency.Store {
	return data.NewIdempotencyStore(d)
}

func NewGroupStore(d *Data) GroupStore {
	return data.NewGroupStore(d)
}

func NewGroupMemberStore(d *Data) GroupMemberStore {
	return data.NewGroupMemberStore(d)
}

func NewGroupApplyStore(d *Data) GroupApplyStore {
	return data.NewGroupApplyStore(d)
}

func NewGroupUsecase(
	tx Transaction,
	recorder EventRecorder,
	groupStore GroupStore,
	memberStore GroupMemberStore,
	applyStore GroupApplyStore,
	idempStore idempotency.Store,
) *GroupUsecase {
	return biz.NewGroupUsecase(tx, recorder, groupStore, memberStore, applyStore, idempStore)
}

func NewHarness(db *gorm.DB) *Harness {
	d := NewDataFromDB(db)
	groupStore := NewGroupStore(d)
	memberStore := NewGroupMemberStore(d)
	applyStore := NewGroupApplyStore(d)
	uc := NewGroupUsecase(NewTransaction(d), NewEventRecorder(d), groupStore, memberStore, applyStore, NewIdempotencyStore(d))
	return &Harness{
		Data:        d,
		GroupStore:  groupStore,
		MemberStore: memberStore,
		ApplyStore:  applyStore,
		Usecase:     uc,
	}
}
