package data

import (
	"context"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"

	messagepb "chat_server/api/gen/message"
	"chat_server/app/connector/internal/biz"
	kafkainfra "chat_server/internal/infra/kafka"
)

var _ biz.IncomingMessageProducer = (*KafkaIncomingMessageProducer)(nil)

type KafkaIncomingMessageProducer struct {
	client *kgo.Client
}

func NewKafkaIncomingMessageProducer() *KafkaIncomingMessageProducer {
	client, err := kafkainfra.NewProducer(kafkainfra.TopicChatMessagesIncoming)
	if err != nil {
		zap.L().Fatal("failed to init kafka incoming message producer", zap.Error(err))
	}
	return &KafkaIncomingMessageProducer{client: client}
}

func NewIncomingMessageProducer() (biz.IncomingMessageProducer, func()) {
	if err := kafkainfra.EnsureTopic(context.Background(), kafkainfra.TopicChatMessagesIncoming); err != nil {
		zap.L().Warn("failed to ensure chat_messages_incoming topic for producer", zap.Error(err))
	}
	producer := NewKafkaIncomingMessageProducer()
	cleanup := func() {
		producer.Close()
	}
	return producer, cleanup
}

func (p *KafkaIncomingMessageProducer) PublishIncomingMessage(ctx context.Context, req *messagepb.SendMessageRequest) error {
	data, err := proto.Marshal(req)
	if err != nil {
		return err
	}
	partitionKey := biz.ResolveSessionPartitionKey(req.SendId, req.ReceiveId)
	return kafkainfra.Publish(ctx, p.client, []byte(partitionKey), data, nil)
}

func (p *KafkaIncomingMessageProducer) Close() {
	if p.client != nil {
		p.client.Close()
	}
}
