package data

import (
	"database/sql"
	"time"

	"chat_server/app/group_service/internal/biz"
)

type GroupInfoPO struct {
	Uuid string `gorm:"column:uuid;primaryKey;type:char(20);not null;comment:群组唯一id" json:"uuid"`

	CreatedAt time.Time `gorm:"column:created_at;not null" json:"created_at"`

	Name string `gorm:"column:name;uniqueIndex:idx_owner_name;type:varchar(20);not null;comment:群名称"`

	Notice string `gorm:"column:notice;type:varchar(500);comment:群公告"`

	MemberCnt int `gorm:"column:member_cnt;default:1;comment:群人数"`

	OwnerId string `gorm:"column:owner_id;uniqueIndex:idx_owner_name;type:char(20);not null;comment:群主uuid"`

	AddMode int8 `gorm:"column:add_mode;default:0;comment:加群方式，0.直接，1.审核"`

	Avatar string `gorm:"column:avatar;type:char(255);default:https://cube.elemecdn.com/0/88/03b0d39583f48206768a7534e55bcpng.png;not null;comment:头像"`

	Status int8 `gorm:"column:status;default:0;comment:状态，0.正常，1.禁用，2.解散"`

	Version int32 `gorm:"column:version;default:0;not null;comment:乐观锁版本号"`
}

func (GroupInfoPO) TableName() string {
	return "group_info"
}

type GroupMemberPO struct {
	GroupUuid string `gorm:"column:group_uuid;type:char(20);primaryKey;not null;comment:群组ID" json:"group_uuid"`

	UserUuid string `gorm:"column:user_uuid;type:char(20);primaryKey;not null;comment:用户ID" json:"user_uuid"`

	Role int8 `gorm:"default:1;comment:1普通成员 2管理员 3群主"`

	MuteUntil sql.NullTime `gorm:"column:mute_until;comment:禁言截止时间"`
}

func (GroupMemberPO) TableName() string {
	return "group_member"
}

type GroupApplyPO struct {
	Uuid string `gorm:"column:uuid;primaryKey;type:char(20);not null;comment:申请id" json:"uuid"`

	ApplicantId string `gorm:"column:applicant_id;index;uniqueIndex:idx_applicant_group;type:char(20);not null;comment:申请人ID"`

	GroupId string `gorm:"column:group_id;index;uniqueIndex:idx_applicant_group;type:char(20);not null;comment:目标群组ID"`

	Status int8 `gorm:"column:status;not null;comment:申请状态，0.申请中，1.通过，2.拒绝，3.拉黑"`

	Message string `gorm:"column:message;type:varchar(100);comment:申请信息"`

	LastApplyAt time.Time `gorm:"column:last_apply_at;type:datetime;not null;comment:最后申请时间"`

	Version int32 `gorm:"column:version;default:1;not null;comment:乐观锁版本号"`
}

func (GroupApplyPO) TableName() string {
	return "group_apply"
}

func toGroupInfoDO(po *GroupInfoPO) *biz.GroupInfo {
	if po == nil {
		return nil
	}
	return &biz.GroupInfo{
		Uuid:      po.Uuid,
		CreatedAt: po.CreatedAt,
		Name:      po.Name,
		Notice:    po.Notice,
		MemberCnt: po.MemberCnt,
		OwnerId:   po.OwnerId,
		AddMode:   po.AddMode,
		Avatar:    po.Avatar,
		Status:    po.Status,
		Version:   po.Version,
	}
}

func toGroupInfoPO(do *biz.GroupInfo) *GroupInfoPO {
	if do == nil {
		return nil
	}
	return &GroupInfoPO{
		Uuid:      do.Uuid,
		CreatedAt: do.CreatedAt,
		Name:      do.Name,
		Notice:    do.Notice,
		MemberCnt: do.MemberCnt,
		OwnerId:   do.OwnerId,
		AddMode:   do.AddMode,
		Avatar:    do.Avatar,
		Status:    do.Status,
		Version:   do.Version,
	}
}

func toGroupInfoSliceDO(poList []GroupInfoPO) []biz.GroupInfo {
	list := make([]biz.GroupInfo, 0, len(poList))
	for i := range poList {
		list = append(list, *toGroupInfoDO(&poList[i]))
	}
	return list
}

func toGroupMemberDO(po *GroupMemberPO) *biz.GroupMember {
	if po == nil {
		return nil
	}
	return &biz.GroupMember{
		GroupUuid: po.GroupUuid,
		UserUuid:  po.UserUuid,
		Role:      po.Role,
		MuteUntil: po.MuteUntil,
	}
}

func toGroupMemberPO(do *biz.GroupMember) *GroupMemberPO {
	if do == nil {
		return nil
	}
	return &GroupMemberPO{
		GroupUuid: do.GroupUuid,
		UserUuid:  do.UserUuid,
		Role:      do.Role,
		MuteUntil: do.MuteUntil,
	}
}

func toGroupApplyDO(po *GroupApplyPO) *biz.GroupApply {
	if po == nil {
		return nil
	}
	return &biz.GroupApply{
		Uuid:        po.Uuid,
		ApplicantId: po.ApplicantId,
		GroupId:     po.GroupId,
		Status:      po.Status,
		Message:     po.Message,
		LastApplyAt: po.LastApplyAt,
		Version:     po.Version,
	}
}

func toGroupApplyPO(do *biz.GroupApply) *GroupApplyPO {
	if do == nil {
		return nil
	}
	return &GroupApplyPO{
		Uuid:        do.Uuid,
		ApplicantId: do.ApplicantId,
		GroupId:     do.GroupId,
		Status:      do.Status,
		Message:     do.Message,
		LastApplyAt: do.LastApplyAt,
		Version:     do.Version,
	}
}
