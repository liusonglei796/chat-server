package biz

import "time"

type Friendship struct {
	UserId string `json:"user_id"`

	FriendId string `json:"friend_id"`

	Status int8 `json:"status"`

	Remark string `json:"remark"`

	Version int64 `json:"version"`
}

type FriendInfo struct {
	FriendId        string `json:"friend_id"`
	FriendName      string `json:"friend_name"`
	FriendAvatar    string `json:"friend_avatar"`
	FriendBirthday  string `json:"friend_birthday"`
	FriendEmail     string `json:"friend_email"`
	FriendPhone     string `json:"friend_phone"`
	FriendGender    int8   `json:"friend_gender"`
	FriendSignature string `json:"friend_signature"`
	Remark          string `json:"remark"`
}

type FriendItem struct {
	UserId   string `json:"user_id"`
	UserName string `json:"user_name"`
	Avatar   string `json:"avatar"`
}

type BatchDeleteRequest struct {
	UuidList []string `json:"uuid_list" binding:"required,min=1"`
}

type BlockFriendRequest struct {
	FriendId string `json:"friend_id" binding:"required"`
}

type GetFriendInfoRequest struct {
	FriendId string `json:"friend_id" form:"friend_id" binding:"required"`
}

type GetFriendListRequest struct {
	Page     int `form:"page" binding:"omitempty,min=1"`
	PageSize int `form:"page_size" binding:"omitempty,min=1,max=100"`
}

type GetJoinedGroupListRequest struct {
	Page     int `form:"page" binding:"omitempty,min=1"`
	PageSize int `form:"page_size" binding:"omitempty,min=1,max=100"`
}

type UpdateRemarkRequest struct {
	FriendId string `json:"friend_id" binding:"required"`
	Remark   string `json:"remark" binding:"max=50"`
}

type FriendApply struct {
	Uuid string `json:"uuid"`

	ApplicantId string `json:"applicant_id"`

	FriendId string `json:"friend_id"`

	Status int8 `json:"status"`

	Message string `json:"message"`

	LastApplyAt time.Time `json:"last_apply_at"`

	Version int32 `json:"version"`
}

type ApplyFriendRequest struct {
	FriendId    string `json:"friend_id" binding:"required"`
	Message     string `json:"message"`
	ClientToken string `json:"client_token"`
}

type FriendApplyListRespond struct {
	ApplicantId     string `json:"applicant_id"`
	ApplicantName   string `json:"applicant_name"`
	ApplicantAvatar string `json:"applicant_avatar"`
	Message         string `json:"message"`
}

type PagedFriendApplyListRespond struct {
	Total int64                    `json:"total"`
	List  []FriendApplyListRespond `json:"list"`
}
