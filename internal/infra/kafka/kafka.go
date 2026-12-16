package kafka

import (
	"context"
	"errors"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"

	"chat_server/internal/infra/config"
)

const (
	TopicDomainEvents         = "domain_events"
	TopicChatMessagesIncoming = "im_chat_messages_incoming"
)

func NewProducer(topic string) (*kgo.Client, error) {
	cfg := config.GetConfig().KafkaConfig
	opts := []kgo.Opt{
		kgo.SeedBrokers(cfg.HostPort),
		kgo.DefaultProduceTopic(topic),
		kgo.RequiredAcks(kgo.AllISRAcks()),
		kgo.RecordPartitioner(kgo.StickyKeyPartitioner(nil)),
	}
	if cfg.Timeout > 0 {
		opts = append(opts, kgo.RecordDeliveryTimeout(cfg.Timeout*time.Second))
	}
	return kgo.NewClient(opts...)
}

type Consumer struct {
	client *kgo.Client
	iter   *kgo.FetchesRecordIter
}

func (c *Consumer) Client() *kgo.Client {
	return c.client
}

func (c *Consumer) ReadRecord(ctx context.Context) (*kgo.Record, error) {
	for {
		if c.iter != nil && !c.iter.Done() {
			return c.iter.Next(), nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		fetches := c.client.PollFetches(ctx)
		if fetches.IsClientClosed() {
			return nil, kgo.ErrClientClosed
		}
		if errs := fetches.Errors(); len(errs) > 0 {
			return nil, errs[0].Err
		}
		c.iter = fetches.RecordIter()
	}
}

func (c *Consumer) Close() {
	if c.client != nil {
		c.client.Close()
	}
}

func (c *Consumer) CommitRecord(ctx context.Context, record *kgo.Record) error {
	return c.client.CommitRecords(ctx, record)
}

func (c *Consumer) CommitRecords(ctx context.Context, records ...*kgo.Record) error {
	return c.client.CommitRecords(ctx, records...)
}

func IsClosed(err error) bool {
	return errors.Is(err, kgo.ErrClientClosed)
}

func NewConsumer(topic, groupID string) (*Consumer, error) {
	cfg := config.GetConfig().KafkaConfig
	opts := []kgo.Opt{
		kgo.SeedBrokers(cfg.HostPort),
		kgo.ConsumerGroup(groupID),
		kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtEnd()),
		kgo.DisableAutoCommit(),
	}
	client, err := kgo.NewClient(opts...)
	if err != nil {
		return nil, err
	}
	return &Consumer{client: client}, nil
}

func EnsureTopic(ctx context.Context, topic string) error {
	cfg := config.GetConfig().KafkaConfig
	cl, err := kgo.NewClient(kgo.SeedBrokers(cfg.HostPort))
	if err != nil {
		return err
	}
	adm := kadm.NewClient(cl)
	defer adm.Close()

	resp, err := adm.CreateTopics(ctx, 3, 1, nil, topic)
	if err != nil {
		return err
	}
	for _, r := range resp {
		if r.Err != nil && !errors.Is(r.Err, kerr.TopicAlreadyExists) {
			return r.Err
		}
	}
	return nil
}

func Publish(ctx context.Context, cl *kgo.Client, key []byte, payload []byte, headers []kgo.RecordHeader) error {
	record := &kgo.Record{
		Key:     key,
		Value:   payload,
		Headers: headers,
	}
	return produce(ctx, cl, record)
}

func produce(ctx context.Context, cl *kgo.Client, record *kgo.Record) error {
	return cl.ProduceSync(ctx, record).FirstErr()
}
