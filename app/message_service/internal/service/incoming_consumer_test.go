package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"

	messagepb "chat_server/api/gen/message"
	"chat_server/app/message_service/internal/biz"
	msgtype "chat_server/pkg/enum/message/message_type"
)

func TestGetMessageListRespond_IncludesEchoAckMetadata(t *testing.T) {
	msg := biz.Message{
		Uuid:        "M999888777",
		ClientMsgId: "c_echo_test_001",
		SessionId:   "P_U100_U200",
		SendId:      "U100",
		ReceiveId:   "U200",
		Type:        int8(msgtype.Text),
		Content:     "echo ack content",
		SeqId:       7,
		CreatedAt:   time.Now(),
	}

	rsp := biz.GetMessageListRespond{
		MessageUuid: msg.Uuid,
		ClientMsgId: msg.ClientMsgId,
		SendId:      msg.SendId,
		ReceiveId:   msg.ReceiveId,
		Type:        msg.Type,
		Content:     msg.Content,
		SeqId:       msg.SeqId,
		CreatedAt:   msg.CreatedAt.Format("2006-01-02 15:04:05"),
	}

	raw, err := json.Marshal(rsp)
	require.NoError(t, err)

	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	assert.Equal(t, "M999888777", decoded["message_uuid"])
	assert.Equal(t, "c_echo_test_001", decoded["client_msg_id"])
	assert.Equal(t, float64(7), decoded["seq_id"])
}

func TestIncomingMessageConsumer_PoisonPill(t *testing.T) {
	uc := biz.NewMessageUsecase(&mockMsgStore{}, &mockSessStore{}, nil, nil)
	consumer := &IncomingMessageConsumer{
		usecase: uc,
		ctx:     context.Background(),
	}

	record := &kgo.Record{
		Key:   []byte("P_U1_U2"),
		Value: []byte("not-a-valid-protobuf-wire-payload-\xff\xff\xff"),
	}
	err := consumer.ProcessRecord(context.Background(), record)
	assert.NoError(t, err, "毒丸消息应静默跳过并返回 nil 以便提交 offset")
}

func TestIsNonRetryableBusinessError(t *testing.T) {
	assert.True(t, isNonRetryableBusinessError(messagepb.ErrorForbidden("被对方拒收")))
	assert.True(t, isNonRetryableBusinessError(messagepb.ErrorInvalidParam("参数错误")))
	assert.False(t, isNonRetryableBusinessError(messagepb.ErrorServerBusy("服务繁忙")))
	assert.False(t, isNonRetryableBusinessError(nil))
}
