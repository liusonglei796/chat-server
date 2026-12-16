package data

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	messagepb "chat_server/api/gen/message"
	"chat_server/app/message_service/internal/biz"
	"chat_server/internal/infra/database"
	"chat_server/internal/infra/dberr"
)

type messageStoreImpl struct {
	db *gorm.DB
}

func NewMessageStore(d *Data) biz.MessageStore {
	var db *gorm.DB
	if d != nil {
		db = d.db
	}
	return &messageStoreImpl{db: db}
}

func (r *messageStoreImpl) FindByUserIdsPaged(ctx context.Context, userOneId, userTwoId string, page, pageSize int) ([]biz.Message, int64, error) {
	var messages []MessagePO
	var total int64

	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	condition := "(send_id = ? AND receive_id = ?) OR (send_id = ? AND receive_id = ?)"

	if err := database.GetDB(ctx, r.db).Model(&MessagePO{}).Where(condition,
		userOneId, userTwoId, userTwoId, userOneId).Count(&total).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "统计私聊消息数量 user1=%s user2=%s", userOneId, userTwoId)
	}

	offset := (page - 1) * pageSize
	if err := database.GetDB(ctx, r.db).Where(condition,
		userOneId, userTwoId, userTwoId, userOneId).
		Order("created_at DESC").
		Offset(offset).
		Limit(pageSize).
		Find(&messages).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "查询消息 user1=%s user2=%s", userOneId, userTwoId)
	}
	return toMessageDOList(messages), total, nil
}

func (r *messageStoreImpl) FindByGroupIdPaged(ctx context.Context, receiveId string, page, pageSize int) ([]biz.Message, int64, error) {
	var messages []MessagePO
	var total int64

	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	if err := database.GetDB(ctx, r.db).Model(&MessagePO{}).Where("receive_id = ?", receiveId).Count(&total).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "统计群消息数量 receive_id=%s", receiveId)
	}

	offset := (page - 1) * pageSize
	if err := database.GetDB(ctx, r.db).Where("receive_id = ?", receiveId).
		Order("created_at DESC").
		Offset(offset).
		Limit(pageSize).
		Find(&messages).Error; err != nil {
		return nil, 0, dberr.WrapDBErrorf(err, "分页查询群消息 receive_id=%s", receiveId)
	}
	return toMessageDOList(messages), total, nil
}

func (r *messageStoreImpl) Create(ctx context.Context, message *biz.Message) error {
	po := toMessagePO(message)
	if err := database.GetDB(ctx, r.db).Clauses(
		clause.OnConflict{
			Columns:   []clause.Column{{Name: "client_msg_id"}},
			DoNothing: true,
		},
	).Create(po).Error; err != nil {
		return dberr.WrapDBError(err, "创建消息")
	}
	message.CreatedAt = po.CreatedAt
	return nil
}

func (r *messageStoreImpl) FindByUuid(ctx context.Context, uuid string) (*biz.Message, error) {
	var msg MessagePO
	if err := database.GetDB(ctx, r.db).Where("uuid = ?", uuid).First(&msg).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, messagepb.ErrorMessageNotFound("消息不存在")
		}
		return nil, dberr.WrapDBErrorf(err, "查找消息 uuid=%s", uuid)
	}
	return toMessageDO(&msg), nil
}

func (r *messageStoreImpl) UpdateContent(ctx context.Context, uuid, content string, msgType int8) (bool, error) {
	result := database.GetDB(ctx, r.db).Model(&MessagePO{}).
		Where("uuid = ? AND type != ?", uuid, msgType).
		Updates(map[string]interface{}{
			"content": content,
			"type":    msgType,
		})
	if result.Error != nil {
		return false, dberr.WrapDBErrorf(result.Error, "更新消息内容 uuid=%s", uuid)
	}
	return result.RowsAffected > 0, nil
}

func applyMessageCursor(query *gorm.DB, cursor string) *gorm.DB {
	if cursor == "" {
		return query.Order("seq_id DESC")
	}
	if seqId, err := strconv.ParseInt(cursor, 10, 64); err == nil && seqId > 0 {
		return query.Where("seq_id < ?", seqId).Order("seq_id DESC")
	}
	return query.Order("seq_id DESC")
}

func (r *messageStoreImpl) findBySessionCursor(ctx context.Context, sessionId, cursor string, pageSize int, errMsg string) (*biz.CursorPageMessageResult, error) {
	var messages []MessagePO

	if pageSize < 1 || pageSize > 100 {
		pageSize = 20
	}

	query := database.GetDB(ctx, r.db).Where("session_id = ?", sessionId)
	query = applyMessageCursor(query, cursor)

	if err := query.Limit(pageSize + 1).Find(&messages).Error; err != nil {
		return nil, dberr.WrapDBErrorf(err, "%s", errMsg)
	}

	hasMore := len(messages) > pageSize
	if hasMore {
		messages = messages[:pageSize]
	}

	dos := toMessageDOList(messages)
	var nextCursor string
	if hasMore {
		nextCursor = biz.ResolveNextCursor(dos)
	}

	return &biz.CursorPageMessageResult{
		Messages:   dos,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

func (r *messageStoreImpl) FindByUserIdsCursor(ctx context.Context, userOneId, userTwoId, cursor string, pageSize int) (*biz.CursorPageMessageResult, error) {
	sessionId := biz.ResolveSessionId(userOneId, userTwoId)
	return r.findBySessionCursor(ctx, sessionId, cursor, pageSize,
		"游标分页查询私聊消息 user1="+userOneId+" user2="+userTwoId)
}

func (r *messageStoreImpl) FindByGroupIdCursor(ctx context.Context, receiveId, cursor string, pageSize int) (*biz.CursorPageMessageResult, error) {
	return r.findBySessionCursor(ctx, receiveId, cursor, pageSize,
		"游标分页查询群消息 receive_id="+receiveId)
}

func (r *messageStoreImpl) FindBySessionIdCursor(ctx context.Context, sessionId, cursor string, pageSize int) (*biz.CursorPageMessageResult, error) {
	return r.findBySessionCursor(ctx, sessionId, cursor, pageSize,
		"游标分页查询会话消息 session_id="+sessionId)
}

func (r *messageStoreImpl) FindBySessionIdSync(ctx context.Context, sessionId string, afterSeq int64, limit int) ([]biz.Message, error) {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	var messages []MessagePO
	if err := database.GetDB(ctx, r.db).
		Where("session_id = ? AND seq_id > ?", sessionId, afterSeq).
		Order("seq_id ASC").
		Limit(limit).
		Find(&messages).Error; err != nil {
		return nil, dberr.WrapDBErrorf(err, "基于Seq增量同步消息 session_id=%s after_seq=%d", sessionId, afterSeq)
	}
	return toMessageDOList(messages), nil
}

func (r *messageStoreImpl) GetMaxSeqBySessionId(ctx context.Context, sessionId string) (int64, error) {
	var maxSeq int64
	if err := database.GetDB(ctx, r.db).Model(&MessagePO{}).
		Where("session_id = ?", sessionId).
		Select("COALESCE(MAX(seq_id), 0)").
		Scan(&maxSeq).Error; err != nil {
		return 0, dberr.WrapDBErrorf(err, "查询会话最大seq_id session_id=%s", sessionId)
	}
	return maxSeq, nil
}

func (r *messageStoreImpl) NextSeq(ctx context.Context, sessionId string) (int64, error) {
	if sessionId == "" {
		return 0, fmt.Errorf("empty session_id")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	runPinned := func(fn func(*gorm.DB) error) error {
		if tx := database.GetDB(ctx, nil); tx != nil {
			return fn(tx)
		}
		if r.db == nil {
			return fmt.Errorf("nil gorm db")
		}
		return r.db.WithContext(ctx).Connection(fn)
	}

	var seq int64
	err := runPinned(func(conn *gorm.DB) error {
		if conn.Dialector != nil && conn.Dialector.Name() == "sqlite" {
			return nextSeqSQLite(conn, sessionId, &seq)
		}
		return nextSeqMySQL(conn, sessionId, &seq)
	})
	if err != nil {
		return 0, dberr.WrapDBErrorf(err, "生成会话SeqID session_id=%s", sessionId)
	}
	if seq <= 0 {
		return 0, fmt.Errorf("生成会话SeqID异常 session_id=%s seq=%d", sessionId, seq)
	}
	return seq, nil
}

func nextSeqMySQL(conn *gorm.DB, sessionId string, seq *int64) error {
	res := conn.Exec(
		"UPDATE session_seq SET last_seq = LAST_INSERT_ID(last_seq + 1), updated_at = NOW() WHERE session_id = ?",
		sessionId,
	)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected > 0 {
		return conn.Raw("SELECT LAST_INSERT_ID()").Scan(seq).Error
	}

	var baseSeq int64
	if err := conn.Raw(
		"SELECT COALESCE(MAX(seq_id), 0) FROM message WHERE session_id = ?",
		sessionId,
	).Scan(&baseSeq).Error; err != nil {
		return err
	}
	if err := conn.Exec(
		"INSERT INTO session_seq (session_id, last_seq, updated_at) VALUES (?, LAST_INSERT_ID(?), NOW()) ON DUPLICATE KEY UPDATE last_seq = LAST_INSERT_ID(last_seq + 1), updated_at = NOW()",
		sessionId, baseSeq+1,
	).Error; err != nil {
		return err
	}
	return conn.Raw("SELECT LAST_INSERT_ID()").Scan(seq).Error
}

func nextSeqSQLite(conn *gorm.DB, sessionId string, seq *int64) error {
	now := time.Now()
	return conn.Transaction(func(tx *gorm.DB) error {
		var seqs []int64
		if err := tx.Raw(
			"UPDATE session_seq SET last_seq = last_seq + 1, updated_at = ? WHERE session_id = ? RETURNING last_seq",
			now, sessionId,
		).Scan(&seqs).Error; err != nil {
			return err
		}
		if len(seqs) > 0 {
			*seq = seqs[0]
			return nil
		}

		var baseSeq int64
		if err := tx.Raw(
			"SELECT COALESCE(MAX(seq_id), 0) FROM message WHERE session_id = ?",
			sessionId,
		).Scan(&baseSeq).Error; err != nil {
			return err
		}
		return tx.Raw(
			"INSERT INTO session_seq (session_id, last_seq, updated_at) VALUES (?, ?, ?) ON CONFLICT(session_id) DO UPDATE SET last_seq = last_seq + 1, updated_at = ? RETURNING last_seq",
			sessionId, baseSeq+1, now, now,
		).Scan(seq).Error
	})
}
