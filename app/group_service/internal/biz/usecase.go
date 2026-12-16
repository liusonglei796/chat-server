package biz

import (
	"context"
	"encoding/json"
	"time"

	"chat_server/internal/infra/idempotency"
	"chat_server/pkg/event"
)

type GroupStore interface {
	FindByUuid(ctx context.Context, uuid string) (*GroupInfo, error)
	FindByOwnerIdPaged(ctx context.Context, ownerId string, page, pageSize int) ([]GroupInfo, int64, error)
	FindByOwnerIdAndName(ctx context.Context, ownerId, name string) (*GroupInfo, error)
	GetGroupList(ctx context.Context, page, pageSize int) ([]GroupInfo, int64, error)
	FindByUuids(ctx context.Context, uuids []string) ([]GroupInfo, error)
	CreateGroup(ctx context.Context, group *GroupInfo) error
	Update(ctx context.Context, group *GroupInfo) error
	UpdateWithVersion(ctx context.Context, uuid string, expectedVersion int32, updates map[string]interface{}) error
	UpdateStatusByUuids(ctx context.Context, uuids []string, status int8) error
	IncrementMemberCount(ctx context.Context, uuid string) error
	IncrementMemberCountWithLimit(ctx context.Context, uuid string, maxLimit int) (bool, error)
	DecrementMemberCountBy(ctx context.Context, uuid string, count int) error
	SoftDeleteByUuids(ctx context.Context, uuids []string) error
	DismissGroupWithCAS(ctx context.Context, uuid, ownerId string) (bool, error)
}

type GroupMemberStore interface {
	FindByGroupUuid(ctx context.Context, groupUuid string) ([]GroupMember, error)
	FindMembersWithUserInfoPaged(ctx context.Context, groupUuid string, page, pageSize int) ([]GroupMemberWithUserInfo, int64, error)
	FindByGroupAndUser(ctx context.Context, groupUuid, userUuid string) (*GroupMember, error)
	CreateGroupMember(ctx context.Context, member *GroupMember) error
	CreateGroupMemberOrIgnore(ctx context.Context, member *GroupMember) (bool, error)
	DeleteByGroupUuid(ctx context.Context, groupUuid string) error
	DeleteByUserUuids(ctx context.Context, groupUuid string, userUuids []string) (int64, error)
	DeleteMemberIfNotOwner(ctx context.Context, groupUuid, userUuid string) (bool, error)
	DeleteByGroupUuids(ctx context.Context, groupUuids []string) error
	GetMemberIdsByGroupUuids(ctx context.Context, groupUuids []string) ([]string, error)
	FindGroupUuidsByUserPaged(ctx context.Context, userUuid string, page, pageSize int) ([]string, int64, error)
	UpdateMuteUntil(ctx context.Context, groupUuid, userUuid string, muteUntil *time.Time) error
}

type GroupApplyStore interface {
	FindByApplicantIdAndGroupId(ctx context.Context, applicantId, groupId string) (*GroupApply, error)
	FindByGroupIdPendingPaged(ctx context.Context, groupId string, page, pageSize int) ([]GroupApply, int64, error)
	CreateApply(ctx context.Context, apply *GroupApply) error
	Update(ctx context.Context, apply *GroupApply) error
	UpdateWithVersion(ctx context.Context, apply *GroupApply, expectedVersion int32) (bool, error)
	UpdateStatusIfPending(ctx context.Context, uuid string, toStatus int8, expectedVersion int32) (bool, error)
}

type GroupUsecase struct {
	tx          Transaction
	recorder    EventRecorder
	groupStore  GroupStore
	memberStore GroupMemberStore
	applyStore  GroupApplyStore
	idempStore  idempotency.Store
}

func NewGroupUsecase(
	tx Transaction,
	recorder EventRecorder,
	groupStore GroupStore,
	memberStore GroupMemberStore,
	applyStore GroupApplyStore,
	idempStore idempotency.Store,
) *GroupUsecase {
	return &GroupUsecase{
		tx:          tx,
		recorder:    recorder,
		groupStore:  groupStore,
		memberStore: memberStore,
		applyStore:  applyStore,
		idempStore:  idempStore,
	}
}

func (uc *GroupUsecase) recordOutboxEvent(ctx context.Context, aggregateId, eventType string, payload []byte) error {
	if uc.recorder == nil {
		return nil
	}
	return uc.recorder.Record(ctx, aggregateId, eventType, payload)
}

func (uc *GroupUsecase) recordGroupCreatedEvent(ctx context.Context, group *GroupInfo) error {
	payload, _ := json.Marshal(event.GroupCreatedEvent{
		GroupId:     group.Uuid,
		OwnerId:     group.OwnerId,
		GroupName:   group.Name,
		GroupAvatar: group.Avatar,
	})
	return uc.recordOutboxEvent(ctx, group.Uuid, event.EventGroupCreated, payload)
}

func (uc *GroupUsecase) recordGroupJoinedEvent(ctx context.Context, groupId, userId, groupName, groupAvatar string) error {
	payload, _ := json.Marshal(event.GroupJoinedEvent{
		GroupId:     groupId,
		UserId:      userId,
		GroupName:   groupName,
		GroupAvatar: groupAvatar,
	})
	return uc.recordOutboxEvent(ctx, groupId, event.EventGroupJoined, payload)
}

func (uc *GroupUsecase) recordGroupDismissedEvent(ctx context.Context, groupId string) error {
	payload, _ := json.Marshal(event.GroupDismissedEvent{
		GroupId: groupId,
	})
	return uc.recordOutboxEvent(ctx, groupId, event.EventGroupDismissed, payload)
}

func (uc *GroupUsecase) recordGroupMemberLeftEvent(ctx context.Context, groupId, userId string) error {
	payload, _ := json.Marshal(event.GroupMemberLeftEvent{
		GroupId: groupId,
		UserId:  userId,
	})
	return uc.recordOutboxEvent(ctx, groupId, event.EventGroupMemberLeft, payload)
}

func (uc *GroupUsecase) recordGroupMemberRemovedEvent(ctx context.Context, groupId, operatorId string, memberUuids []string) error {
	payload, _ := json.Marshal(event.GroupMemberRemovedEvent{
		GroupId:     groupId,
		OperatorId:  operatorId,
		MemberUuids: memberUuids,
	})
	return uc.recordOutboxEvent(ctx, groupId, event.EventGroupMemberRemoved, payload)
}
