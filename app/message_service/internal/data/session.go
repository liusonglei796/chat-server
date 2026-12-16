package data

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"

	"chat_server/app/message_service/internal/biz"
	"chat_server/internal/infra/database"
	"chat_server/internal/infra/dberr"
	"chat_server/internal/infra/logger"
)

type sessionStoreImpl struct {
	db *gorm.DB
}

func NewSessionStore(d *Data) biz.SessionStore {
	var db *gorm.DB
	if d != nil {
		db = d.db
	}
	return &sessionStoreImpl{db: db}
}

func (r *sessionStoreImpl) FindByUuid(ctx context.Context, uuid string) (*biz.Session, error) {
	var session SessionPO
	if err := database.GetDB(ctx, r.db).Where("uuid = ?", uuid).First(&session).Error; err != nil {
		return nil, dberr.WrapDBErrorf(err, "查询会话 uuid=%s", uuid)
	}
	return toSessionDO(&session), nil
}

func (r *sessionStoreImpl) FindBySendIdAndReceiveId(ctx context.Context, sendId, receiveId string) (*biz.Session, error) {
	var session SessionPO
	if err := database.GetDB(ctx, r.db).Where("send_id = ? AND receive_id = ?", sendId, receiveId).First(&session).Error; err != nil {
		return nil, dberr.WrapDBErrorf(err, "查询会话 send_id=%s receive_id=%s", sendId, receiveId)
	}
	return toSessionDO(&session), nil
}

func (r *sessionStoreImpl) FindBySendIdAndReceiveIdUnscoped(ctx context.Context, sendId, receiveId string) (*biz.Session, error) {
	return r.FindBySendIdAndReceiveId(ctx, sendId, receiveId)
}

func (r *sessionStoreImpl) FindBySendIdAndTypePaged(ctx context.Context, sendId string, receiveIdPrefix string, page, pageSize int) ([]biz.Session, int64, error) {
	var sessions []SessionPO
	var total int64

	condition := database.GetDB(ctx, r.db).Model(&SessionPO{}).Where("send_id = ? AND receive_id LIKE ?", sendId, receiveIdPrefix+"%")

	if err := condition.Count(&total).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "统计会话数量 send_id=%s type=%s", sendId, receiveIdPrefix)
	}

	offset := (page - 1) * pageSize
	if err := database.GetDB(ctx, r.db).Where("send_id = ? AND receive_id LIKE ?", sendId, receiveIdPrefix+"%").
		Order("is_pinned DESC, last_message_at DESC").
		Offset(offset).
		Limit(pageSize).
		Find(&sessions).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "分页查询会话 send_id=%s type=%s", sendId, receiveIdPrefix)
	}
	return toSessionDOList(sessions), total, nil
}

func encodeSessionCursor(s SessionPO) string {
	pinVal := 0
	if s.IsPinned {
		pinVal = 1
	}
	var ts int64
	if s.LastMessageAt.Valid {
		ts = s.LastMessageAt.Time.Unix()
	} else {
		ts = s.CreatedAt.Unix()
	}
	return fmt.Sprintf("%d_%d", pinVal, ts)
}

func parseSessionCursor(cursor string) (isPinned bool, timestamp int64, ok bool) {
	if cursor == "" {
		return false, 0, false
	}
	if idx := strings.IndexByte(cursor, '_'); idx != -1 {
		pinVal, err1 := strconv.Atoi(cursor[:idx])
		ts, err2 := strconv.ParseInt(cursor[idx+1:], 10, 64)
		if err1 == nil && err2 == nil {
			return pinVal == 1, ts, true
		}
	} else if idx := strings.IndexByte(cursor, ':'); idx != -1 {
		pinVal, err1 := strconv.Atoi(cursor[:idx])
		ts, err2 := strconv.ParseInt(cursor[idx+1:], 10, 64)
		if err1 == nil && err2 == nil {
			return pinVal == 1, ts, true
		}
	}
	if ts, err := strconv.ParseInt(cursor, 10, 64); err == nil {
		return false, ts, true
	}
	return false, 0, false
}

func (r *sessionStoreImpl) FindBySendIdAndTypeCursor(ctx context.Context, sendId string, receiveIdPrefix, cursor string, pageSize int) (*biz.CursorPageSessionResult, error) {
	var sessions []SessionPO

	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	query := database.GetDB(ctx, r.db).Where("send_id = ? AND receive_id LIKE ?", sendId, receiveIdPrefix+"%")

	if cursor != "" {
		isPinned, ts, ok := parseSessionCursor(cursor)
		if !ok {
			logger.FromContext(ctx).Warn("parse session cursor failed, ignore cursor", zap.String("cursor", cursor))
		} else {
			cursorTime := time.Unix(ts, 0)
			if isPinned {
				query = query.Where("(is_pinned = ? AND (last_message_at < ? OR (last_message_at IS NULL AND created_at < ?))) OR is_pinned = ?",
					true, cursorTime, cursorTime, false)
			} else {
				query = query.Where("is_pinned = ? AND (last_message_at < ? OR (last_message_at IS NULL AND created_at < ?))",
					false, cursorTime, cursorTime)
			}
		}
	}

	if err := query.
		Order("is_pinned DESC, last_message_at DESC, created_at DESC").
		Limit(pageSize + 1).
		Find(&sessions).Error; err != nil {
		return nil, dberr.WrapDBErrorf(err, "游标分页查询会话 send_id=%s type=%s", sendId, receiveIdPrefix)
	}

	hasMore := len(sessions) > pageSize
	if hasMore {
		sessions = sessions[:pageSize]
	}

	var nextCursor string
	if len(sessions) > 0 && hasMore {
		lastSession := sessions[len(sessions)-1]
		nextCursor = encodeSessionCursor(lastSession)
	}

	return &biz.CursorPageSessionResult{
		Sessions:   toSessionDOList(sessions),
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

func (r *sessionStoreImpl) CreateSession(ctx context.Context, session *biz.Session) error {
	po := toSessionPO(session)
	if err := database.GetDB(ctx, r.db).Create(po).Error; err != nil {
		if dberr.IsDuplicateKey(err) {
			var existing SessionPO
			if queryErr := database.GetDB(ctx, r.db).Where("send_id = ? AND receive_id = ?", po.SendId, po.ReceiveId).First(&existing).Error; queryErr == nil {
				session.Uuid = existing.Uuid
				session.CreatedAt = existing.CreatedAt
				return nil
			}
			return fmt.Errorf("%w: %v", biz.ErrDuplicateKey, dberr.WrapDBError(err, "创建会话"))
		}
		return dberr.WrapDBError(err, "创建会话")
	}
	session.Uuid = po.Uuid
	session.CreatedAt = po.CreatedAt
	return nil
}

func (r *sessionStoreImpl) SoftDeleteByUuids(ctx context.Context, uuids []string) error {
	if len(uuids) == 0 {
		return nil
	}
	if err := database.GetDB(ctx, r.db).Where("uuid IN ?", uuids).Delete(&SessionPO{}).Error; err != nil {
		return dberr.WrapDBError(err, "批量删除会话")
	}
	return nil
}

func (r *sessionStoreImpl) SoftDeleteByUsers(ctx context.Context, userUuids []string) error {
	if len(userUuids) == 0 {
		return nil
	}
	if err := database.GetDB(ctx, r.db).Where("send_id IN ? OR receive_id IN ?", userUuids, userUuids).Delete(&SessionPO{}).Error; err != nil {
		return dberr.WrapDBError(err, "批量删除会话")
	}
	return nil
}

func (r *sessionStoreImpl) UpdateByReceiveId(ctx context.Context, receiveId string, updates map[string]interface{}) error {
	if err := database.GetDB(ctx, r.db).Model(&SessionPO{}).Where("receive_id = ?", receiveId).Updates(updates).Error; err != nil {
		return dberr.WrapDBErrorf(err, "批量更新会话 receive_id=%s", receiveId)
	}
	return nil
}

func (r *sessionStoreImpl) UpdateLastMessage(ctx context.Context, sendId, receiveId, content string, msgType int8, msgTime time.Time, seqId int64) (bool, error) {
	updates := map[string]interface{}{
		"last_message":      content,
		"last_message_at":   msgTime,
		"last_message_type": msgType,
	}
	if seqId > 0 {
		updates["last_seq_id"] = seqId
	}

	query := database.GetDB(ctx, r.db).Model(&SessionPO{}).Where("send_id = ? AND receive_id = ?", sendId, receiveId)
	if seqId > 0 {
		query = query.Where("(last_seq_id = 0 OR last_seq_id <= ?)", seqId)
	} else {
		query = query.Where("(last_message_at IS NULL OR last_message_at <= ?)", msgTime)
	}

	result := query.Updates(updates)
	if result.Error != nil {
		return false, dberr.WrapDBErrorf(result.Error, "更新会话最后消息 send_id=%s receive_id=%s", sendId, receiveId)
	}
	return result.RowsAffected > 0, nil
}

func (r *sessionStoreImpl) UpdatePinStatus(ctx context.Context, uuid string, isPinned bool) error {
	if err := database.GetDB(ctx, r.db).Model(&SessionPO{}).
		Where("uuid = ? AND is_pinned != ?", uuid, isPinned).
		Update("is_pinned", isPinned).Error; err != nil {
		return dberr.WrapDBErrorf(err, "更新会话置顶状态 uuid=%s", uuid)
	}
	return nil
}
