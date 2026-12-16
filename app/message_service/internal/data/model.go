package data

import (
	"database/sql"
	"time"

	"chat_server/app/message_service/internal/biz"
)

type MessagePO struct {
	Uuid string `gorm:"column:uuid;primaryKey;type:char(20);not null;index:idx_session_uuid,priority:2;index:idx_receive_uuid,priority:2;comment:消息雪花ID" json:"uuid"`

	CreatedAt time.Time `gorm:"column:created_at;not null" json:"created_at"`

	ClientMsgId string `gorm:"column:client_msg_id;uniqueIndex;type:varchar(64);default:null;comment:客户端消息唯一标识"`

	SessionId string `gorm:"column:session_id;type:varchar(64);not null;index:idx_session_uuid,priority:1;comment:会话uuid"`

	SeqId int64 `gorm:"column:seq_id;not null;default:0;comment:会话内单调递增序号"`

	Type int8 `gorm:"column:type;not null;comment:消息类型，0.文本，2.文件，4.撤回"`

	Content string `gorm:"column:content;type:TEXT;comment:消息内容"`

	Url string `gorm:"column:url;type:char(255);comment:消息url"`

	SendId string `gorm:"column:send_id;index;type:char(20);not null;comment:发送者uuid"`

	ReceiveId string `gorm:"column:receive_id;index;type:char(20);not null;index:idx_receive_uuid,priority:1;comment:接受者uuid"`

	FileType string `gorm:"column:file_type;type:char(50);comment:文件类型"`

	FileName string `gorm:"column:file_name;type:varchar(50);comment:文件名"`

	FileSize string `gorm:"column:file_size;type:char(20);comment:文件大小"`
}

func (MessagePO) TableName() string {
	return "message"
}

type SessionPO struct {
	Uuid string `gorm:"column:uuid;primaryKey;type:char(20);not null;comment:会话uuid" json:"uuid"`

	CreatedAt time.Time `gorm:"column:created_at;not null" json:"created_at"`

	SendId string `gorm:"column:send_id;index;type:char(20);not null;uniqueIndex:idx_send_receive;comment:创建会话人id"`

	ReceiveId string `gorm:"column:receive_id;index;type:char(20);not null;uniqueIndex:idx_send_receive;comment:接受会话人id"`

	LastMessage string `gorm:"column:last_message;type:TEXT;comment:最新的消息"`

	LastMessageAt sql.NullTime `gorm:"column:last_message_at;type:datetime;comment:最近接收时间"`

	LastMessageType int8 `gorm:"column:last_message_type;default:0;comment:最新消息类型"`

	LastSeqId int64 `gorm:"column:last_seq_id;default:0;comment:会话内最新消息序列号"`

	IsPinned bool `gorm:"column:is_pinned;default:false;comment:是否置顶"`
}

func (SessionPO) TableName() string {
	return "session"
}

type SessionSeqPO struct {
	SessionId string `gorm:"column:session_id;primaryKey;type:varchar(64);not null;comment:会话唯一标识" json:"session_id"`

	LastSeq int64 `gorm:"column:last_seq;type:bigint;not null;default:0;comment:当前最大序号" json:"last_seq"`

	UpdatedAt time.Time `gorm:"column:updated_at;type:datetime;not null;comment:最后更新时间" json:"updated_at"`
}

func (SessionSeqPO) TableName() string {
	return "session_seq"
}

func toMessagePO(m *biz.Message) *MessagePO {
	if m == nil {
		return nil
	}
	return &MessagePO{
		Uuid:        m.Uuid,
		CreatedAt:   m.CreatedAt,
		ClientMsgId: m.ClientMsgId,
		SessionId:   m.SessionId,
		SeqId:       m.SeqId,
		Type:        m.Type,
		Content:     m.Content,
		Url:         m.Url,
		SendId:      m.SendId,
		ReceiveId:   m.ReceiveId,
		FileType:    m.FileType,
		FileName:    m.FileName,
		FileSize:    m.FileSize,
	}
}

func toMessageDO(po *MessagePO) *biz.Message {
	if po == nil {
		return nil
	}
	return &biz.Message{
		Uuid:        po.Uuid,
		CreatedAt:   po.CreatedAt,
		ClientMsgId: po.ClientMsgId,
		SessionId:   po.SessionId,
		SeqId:       po.SeqId,
		Type:        po.Type,
		Content:     po.Content,
		Url:         po.Url,
		SendId:      po.SendId,
		ReceiveId:   po.ReceiveId,
		FileType:    po.FileType,
		FileName:    po.FileName,
		FileSize:    po.FileSize,
	}
}

func toMessageDOList(pos []MessagePO) []biz.Message {
	if len(pos) == 0 {
		return nil
	}
	res := make([]biz.Message, 0, len(pos))
	for i := range pos {
		res = append(res, *toMessageDO(&pos[i]))
	}
	return res
}

func toSessionPO(s *biz.Session) *SessionPO {
	if s == nil {
		return nil
	}
	return &SessionPO{
		Uuid:            s.Uuid,
		CreatedAt:       s.CreatedAt,
		SendId:          s.SendId,
		ReceiveId:       s.ReceiveId,
		LastMessage:     s.LastMessage,
		LastMessageAt:   s.LastMessageAt,
		LastMessageType: s.LastMessageType,
		LastSeqId:       s.LastSeqId,
		IsPinned:        s.IsPinned,
	}
}

func toSessionDO(po *SessionPO) *biz.Session {
	if po == nil {
		return nil
	}
	return &biz.Session{
		Uuid:            po.Uuid,
		CreatedAt:       po.CreatedAt,
		SendId:          po.SendId,
		ReceiveId:       po.ReceiveId,
		LastMessage:     po.LastMessage,
		LastMessageAt:   po.LastMessageAt,
		LastMessageType: po.LastMessageType,
		LastSeqId:       po.LastSeqId,
		IsPinned:        po.IsPinned,
	}
}

func toSessionDOList(pos []SessionPO) []biz.Session {
	if len(pos) == 0 {
		return nil
	}
	res := make([]biz.Session, 0, len(pos))
	for i := range pos {
		res = append(res, *toSessionDO(&pos[i]))
	}
	return res
}
