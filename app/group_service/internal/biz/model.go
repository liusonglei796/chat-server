package biz

import (
	"database/sql"
	"time"
)

type GroupInfo struct {
	Uuid string `json:"uuid"`

	CreatedAt time.Time `json:"created_at"`

	Name string `json:"name"`

	Notice string `json:"notice"`

	MemberCnt int `json:"member_cnt"`

	OwnerId string `json:"owner_id"`

	AddMode int8 `json:"add_mode"`

	Avatar string `json:"avatar"`

	Status int8 `json:"status"`

	Version int32 `json:"version"`
}

type GroupMember struct {
	GroupUuid string `json:"group_uuid"`

	UserUuid string `json:"user_uuid"`

	Role int8 `json:"role"`

	MuteUntil sql.NullTime `json:"mute_until"`
}

type GroupMemberWithUserInfo struct {
	UserId   string `json:"userId"`
	Nickname string `json:"nickname"`
	Avatar   string `json:"avatar"`
}

type GroupApply struct {
	Uuid string `json:"uuid"`

	ApplicantId string `json:"applicant_id"`

	GroupId string `json:"group_id"`

	Status int8 `json:"status"`

	Message string `json:"message"`

	LastApplyAt time.Time `json:"last_apply_at"`

	Version int32 `json:"version"`
}

type CheckGroupAddModeRequest struct {
	GroupId string `json:"group_id" form:"group_id" binding:"required"`
}

type CreateGroupRequest struct {
	Name        string `json:"name" binding:"required"`
	Notice      string `json:"notice"`
	AddMode     int8   `json:"add_mode"`
	Avatar      string `json:"avatar"`
	ClientToken string `json:"client_token"`
}

type DismissGroupRequest struct {
	GroupId string `json:"group_id" binding:"required"`
}

type GetGroupInfoRequest struct {
	GroupId string `json:"group_id" form:"group_id" binding:"required"`
}

type GetGroupMemberListRequest struct {
	GroupId  string `json:"group_id" form:"group_id" binding:"required"`
	Page     int    `form:"page"`
	PageSize int    `form:"page_size"`
}

type LeaveGroupRequest struct {
	GroupId string `json:"group_id" binding:"required"`
}

type MuteMemberRequest struct {
	GroupId  string `json:"group_id" binding:"required"`
	UserId   string `json:"user_id" binding:"required"`
	Duration int    `json:"duration" binding:"min=0"`
}

type RemoveGroupMembersRequest struct {
	GroupId  string   `json:"group_id" binding:"required"`
	UuidList []string `json:"uuid_list" binding:"required,min=1"`
}

type UpdateGroupInfoRequest struct {
	Uuid    string  `json:"uuid" binding:"required"`
	Name    *string `json:"name"`
	Avatar  *string `json:"avatar"`
	AddMode *int8   `json:"add_mode"`
	Notice  *string `json:"notice"`
	Version *int32  `json:"version" binding:"required"`
}

type GetGroupInfoRespond struct {
	Uuid      string `json:"uuid"`
	Name      string `json:"name"`
	Notice    string `json:"notice"`
	MemberCnt int    `json:"member_cnt"`
	OwnerId   string `json:"owner_id"`
	AddMode   int8   `json:"add_mode"`
	Status    int8   `json:"status"`
	Avatar    string `json:"avatar"`
	IsDeleted bool   `json:"is_deleted"`
	Version   int32  `json:"version"`
}

type GetGroupMemberListRespond struct {
	UserId   string `json:"user_id"`
	Nickname string `json:"nickname"`
	Avatar   string `json:"avatar"`
}

type MyGroupListRespond struct {
	GroupId   string `json:"groupId"`
	GroupName string `json:"groupName"`
	Avatar    string `json:"avatar"`
}

type PublicGroupInfoRespond struct {
	GroupId     string `json:"group_id"`
	GroupName   string `json:"group_name"`
	GroupAvatar string `json:"group_avatar"`
	GroupNotice string `json:"group_notice"`
	MemberCnt   int    `json:"member_cnt"`
	OwnerId     string `json:"owner_id"`
	AddMode     int8   `json:"add_mode"`
}

type ApplyGroupRequest struct {
	GroupId     string `json:"group_id" binding:"required"`
	Message     string `json:"message"`
	ClientToken string `json:"client_token"`
}

type GroupApplyListRespond struct {
	ApplicantId     string `json:"applicant_id"`
	ApplicantName   string `json:"applicant_name"`
	ApplicantAvatar string `json:"applicant_avatar"`
	Message         string `json:"message"`
}

type PagedGroupApplyListRespond struct {
	Total int64                   `json:"total"`
	List  []GroupApplyListRespond `json:"list"`
}
