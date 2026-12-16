package service

import (
	"context"
	"fmt"
	"os"

	"go.uber.org/zap"

	"chat_server/app/message_service/internal/biz"
	kafkainfra "chat_server/internal/infra/kafka"
	"chat_server/internal/infra/logger"
	outboxinfra "chat_server/internal/infra/outbox"
)

type DomainEventConsumer struct {
	reader  *kafkainfra.Consumer
	handler *biz.SessionEventHandler
	quit    chan os.Signal
}

func NewDomainEventConsumer(handler *biz.SessionEventHandler) (*DomainEventConsumer, func()) {
	if err := kafkainfra.EnsureTopic(context.Background(), kafkainfra.TopicDomainEvents); err != nil {
		zap.L().Fatal("failed to ensure domain_events topic", zap.Error(err))
	}
	reader, err := kafkainfra.NewConsumer(kafkainfra.TopicDomainEvents, "message_domain_events")
	if err != nil {
		zap.L().Fatal("failed to init message kafka consumer", zap.Error(err))
	}
	c := &DomainEventConsumer{
		reader:  reader,
		handler: handler,
		quit:    make(chan os.Signal, 1),
	}
	c.Start()
	cleanup := func() {
		c.Close()
	}
	return c, cleanup
}

func (c *DomainEventConsumer) Start() {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				zap.L().Error(fmt.Sprintf("domain event consumer panic: %v", r))
			}
		}()
		for {
			msg, err := c.reader.ReadRecord(context.Background())
			if err != nil {
				if kafkainfra.IsClosed(err) {
					return
				}
				zap.L().Error("read domain event error", zap.Error(err))
				continue
			}
			eventType := outboxinfra.ExtractEventType(msg.Headers)
			handleCtx := context.Background()
			err = c.handler.Handle(handleCtx, eventType, msg.Value)
			if err != nil {
				logger.FromContext(handleCtx).Error("handle domain event error", zap.String("type", eventType), zap.Error(err))
				continue
			}
			if err := c.reader.CommitRecord(context.Background(), msg); err != nil {
				logger.FromContext(handleCtx).Error("commit kafka offset error", zap.String("type", eventType), zap.Error(err))
			}
		}
	}()
}

func (c *DomainEventConsumer) Close() {
	if c.reader != nil {
		c.reader.Close()
	}
}
