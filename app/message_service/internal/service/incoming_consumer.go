package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	kerrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"

	messagepb "chat_server/api/gen/message"
	"chat_server/app/message_service/internal/biz"
	kafkainfra "chat_server/internal/infra/kafka"
	"chat_server/internal/infra/logger"
)

const incomingConsumerGroupID = "message_service_incoming_group"

type IncomingMessageConsumer struct {
	reader  *kafkainfra.Consumer
	usecase *biz.MessageUsecase
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

func NewIncomingMessageConsumer(usecase *biz.MessageUsecase) (*IncomingMessageConsumer, func()) {
	if err := kafkainfra.EnsureTopic(context.Background(), kafkainfra.TopicChatMessagesIncoming); err != nil {
		zap.L().Warn("failed to ensure chat_messages_incoming topic for consumer", zap.Error(err))
	}
	reader, err := kafkainfra.NewConsumer(kafkainfra.TopicChatMessagesIncoming, incomingConsumerGroupID)
	if err != nil {
		zap.L().Fatal("failed to init kafka incoming message consumer", zap.Error(err))
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &IncomingMessageConsumer{
		reader:  reader,
		usecase: usecase,
		ctx:     ctx,
		cancel:  cancel,
	}
	c.Start()
	cleanup := func() {
		c.Close()
	}
	return c, cleanup
}

func isNonRetryableBusinessError(err error) bool {
	if err == nil {
		return false
	}
	if se := kerrors.FromError(err); se != nil {
		if se.Code == 400 || se.Code == 401 || se.Code == 403 || se.Code == 404 {
			return true
		}
	}
	return false
}

func (c *IncomingMessageConsumer) ProcessRecord(ctx context.Context, msg *kgo.Record) error {
	var pbReq messagepb.SendMessageRequest
	if err := proto.Unmarshal(msg.Value, &pbReq); err != nil {
		logger.FromContext(ctx).Error("unmarshal incoming chat message proto error", zap.Error(err))
		return nil
	}

	chatReq := biz.ChatMessageRequest{
		SessionId:   pbReq.SessionId,
		Type:        int8(pbReq.Type),
		Content:     pbReq.Content,
		Url:         pbReq.Url,
		SendId:      pbReq.SendId,
		SendName:    pbReq.SendName,
		SendAvatar:  pbReq.SendAvatar,
		ReceiveId:   pbReq.ReceiveId,
		FileSize:    pbReq.FileSize,
		FileType:    pbReq.FileType,
		FileName:    pbReq.FileName,
		ClientMsgId: pbReq.ClientMsgId,
	}

	var execErr error
	const maxRetries = 3
	for attempt := 1; attempt <= maxRetries; attempt++ {
		execCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, execErr = c.usecase.SendMessage(execCtx, chatReq)
		cancel()

		if execErr == nil {
			break
		}
		if isNonRetryableBusinessError(execErr) {
			break
		}
		if attempt < maxRetries {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
	}

	if execErr != nil {
		if !isNonRetryableBusinessError(execErr) {
			logger.FromContext(ctx).Error("consume incoming message failed after retries",
				zap.String("sendId", pbReq.SendId),
				zap.String("receiveId", pbReq.ReceiveId),
				zap.String("clientMsgId", pbReq.ClientMsgId),
				zap.Error(execErr),
			)
		} else {
			logger.FromContext(ctx).Info("incoming message rejected by business rule",
				zap.String("sendId", pbReq.SendId),
				zap.String("receiveId", pbReq.ReceiveId),
				zap.String("clientMsgId", pbReq.ClientMsgId),
				zap.Error(execErr),
			)
		}
		if pbReq.SendId != "" {
			errPayload, _ := json.Marshal(map[string]interface{}{
				"type":          "error",
				"client_msg_id": pbReq.ClientMsgId,
				"message":       execErr.Error(),
			})
			c.usecase.TrySendBack(pbReq.SendId, "", errPayload)
		}
		return execErr
	}
	return nil
}

func (c *IncomingMessageConsumer) Start() {
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				logger.FromContext(c.ctx).Error(fmt.Sprintf("incoming message consumer panic: %v", r))
			}
		}()
		for {
			if c.ctx.Err() != nil {
				return
			}
			msg, err := c.reader.ReadRecord(c.ctx)
			if err != nil {
				if kafkainfra.IsClosed(err) || c.ctx.Err() != nil {
					return
				}
				logger.FromContext(c.ctx).Error("read incoming message record error", zap.Error(err))
				continue
			}

			_ = c.ProcessRecord(c.ctx, msg)

			if err := c.reader.CommitRecord(c.ctx, msg); err != nil {
				if kafkainfra.IsClosed(err) || c.ctx.Err() != nil {
					return
				}
				logger.FromContext(c.ctx).Error("commit kafka offset for incoming message error", zap.Error(err))
			}
		}
	}()
}

func (c *IncomingMessageConsumer) Close() {
	if c.cancel != nil {
		c.cancel()
	}
	if c.reader != nil {
		c.reader.Close()
	}
	c.wg.Wait()
}
