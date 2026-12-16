package biz

import (
	"database/sql"
	"time"
)

type Message struct {
	Uuid string `json:"uuid"`

	CreatedAt time.Time `json:"created_at"`

	ClientMsgId string

	SessionId string

	SeqId int64

	Type int8

	Content string

	Url string

	SendId string

	ReceiveId string

	FileType string

	FileName string

	FileSize string
}

type Session struct {
	Uuid string `json:"uuid"`

	CreatedAt time.Time `json:"created_at"`

	SendId string

	ReceiveId string

	LastMessage string

	LastMessageAt sql.NullTime

	LastMessageType int8

	LastSeqId int64

	IsPinned bool
}

type CursorPageMessageResult struct {
	Messages   []Message
	NextCursor string
	HasMore    bool
}

type CursorPageSessionResult struct {
	Sessions   []Session
	NextCursor string
	HasMore    bool
}

type ChatMessageRequest struct {
	SessionId   string `json:"session_id"`
	Type        int8   `json:"type" binding:"required"`
	Content     string `json:"content"`
	Url         string `json:"url"`
	SendId      string `json:"send_id" binding:"required"`
	SendName    string `json:"send_name"`
	SendAvatar  string `json:"send_avatar"`
	ReceiveId   string `json:"receive_id" binding:"required"`
	FileSize    string `json:"file_size"`
	FileType    string `json:"file_type"`
	FileName    string `json:"file_name"`
	ClientMsgId string `json:"client_msg_id"`
}

type GetMessageListRequest struct {
	TargetId string `form:"target_id" binding:"required"`
	Page     int    `form:"page"`
	PageSize int    `form:"page_size"`
	Cursor   string `form:"cursor"`
}

type RecallMessageRequest struct {
	MessageUuid string `json:"message_uuid" binding:"required"`
}

type GetMessageListRespond struct {
	MessageUuid string `json:"message_uuid,omitempty"`
	ClientMsgId string `json:"client_msg_id,omitempty"`
	SendId      string `json:"send_id"`
	SendName    string `json:"send_name"`
	SendAvatar  string `json:"send_avatar"`
	ReceiveId   string `json:"receive_id"`
	Type        int8   `json:"type"`
	Content     string `json:"content"`
	Url         string `json:"url"`
	FileType    string `json:"file_type"`
	FileName    string `json:"file_name"`
	FileSize    string `json:"file_size"`
	SeqId       int64  `json:"seq_id"`
	CreatedAt   string `json:"created_at"`
}

type SendMessageRespond struct {
	MessageUuid string `json:"message_uuid"`
	SeqId       int64  `json:"seq_id"`
	CreatedAt   string `json:"created_at"`
}

type CheckSessionAllowedRequest struct {
	ReceiveId string `json:"receive_id" form:"receive_id" binding:"required"`
}

type GetSessionListRequest struct {
	Page     int    `form:"page"`
	PageSize int    `form:"page_size"`
	Cursor   string `form:"cursor"`
}

type OpenSessionRequest struct {
	ReceiveId   string `json:"receive_id" binding:"required"`
	ClientToken string `json:"client_token"`
}

type PinSessionRequest struct {
	SessionId string `json:"session_id" form:"session_id"`
	Uuid      string `json:"uuid"`
	IsPinned  bool   `json:"is_pinned"`
}

type GroupSessionListRespond struct {
	SessionId       string `json:"session_id"`
	GroupName       string `json:"group_name"`
	GroupId         string `json:"group_id"`
	Avatar          string `json:"avatar"`
	LastMessage     string `json:"last_message"`
	LastMessageTime string `json:"last_message_time"`
	LastMessageType int8   `json:"last_message_type"`
	LastSeqId       int64  `json:"last_seq_id"`
	IsPinned        bool   `json:"is_pinned"`
}

type UserSessionListRespond struct {
	SessionId       string `json:"session_id"`
	Avatar          string `json:"avatar"`
	UserId          string `json:"user_id"`
	Username        string `json:"user_name"`
	LastMessage     string `json:"last_message"`
	LastMessageTime string `json:"last_message_time"`
	LastMessageType int8   `json:"last_message_type"`
	LastSeqId       int64  `json:"last_seq_id"`
	IsPinned        bool   `json:"is_pinned"`
}
