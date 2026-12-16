package biz

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/wire"

	messagepb "chat_server/api/gen/message"
)

var ProviderSet = wire.NewSet(ProvideConnectorServer, ProvideConnHub)

type IncomingMessageProducer interface {
	PublishIncomingMessage(ctx context.Context, req *messagepb.SendMessageRequest) error
	Close()
}

func ResolveSessionPartitionKey(sendId, receiveId string) string {
	if strings.HasPrefix(receiveId, "G") {
		return receiveId
	}
	if sendId > receiveId {
		sendId, receiveId = receiveId, sendId
	}
	return fmt.Sprintf("P_%s_%s", sendId, receiveId)
}
