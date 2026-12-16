package data

import (
	"context"

	"github.com/twmb/franz-go/pkg/kgo"

	"chat_server/app/cdc_service/internal/biz"
	kafkainfra "chat_server/internal/infra/kafka"
)

func MakeKafkaPublishFunc(cl *kgo.Client) biz.PublishFunc {
	return func(ctx context.Context, key []byte, payload []byte, headers []kgo.RecordHeader) error {
		return kafkainfra.Publish(ctx, cl, key, payload, headers)
	}
}
