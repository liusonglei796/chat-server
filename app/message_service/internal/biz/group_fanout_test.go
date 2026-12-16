package biz

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	grouppb "chat_server/api/gen/group"
	grpcinfra "chat_server/internal/infra/grpc_client"
	msgtype "chat_server/pkg/enum/message/message_type"
)

func TestGetGroupMemberIds_DirectGRPC(t *testing.T) {
	oldGroupClient := grpcinfra.GroupClient
	t.Cleanup(func() { grpcinfra.GroupClient = oldGroupClient })

	groupCli := &mockGroupClient{
		listMemberIdsFn: func(_ context.Context, in *grouppb.ListGroupMemberIdsRequest) (*grouppb.ListGroupMemberIdsResponse, error) {
			return &grouppb.ListGroupMemberIdsResponse{UserIds: []string{"U1", "U2", "U3"}}, nil
		},
	}
	grpcinfra.GroupClient = groupCli

	uc := NewMessageUsecase(nil, nil, newMockRouteStore(), nil)
	got, err := uc.getGroupMemberIds(context.Background(), "G1")
	require.NoError(t, err)
	assert.Equal(t, []string{"U1", "U2", "U3"}, got)
	assert.Equal(t, int32(1), groupCli.listMemberCalls.Load())
}

func TestDispatchToGroup_GoNativeFanout(t *testing.T) {
	oldGroupClient := grpcinfra.GroupClient
	t.Cleanup(func() { grpcinfra.GroupClient = oldGroupClient })

	grpcinfra.GroupClient = &mockGroupClient{
		listMemberIdsFn: func(_ context.Context, in *grouppb.ListGroupMemberIdsRequest) (*grouppb.ListGroupMemberIdsResponse, error) {
			return &grouppb.ListGroupMemberIdsResponse{UserIds: []string{"U1001", "U1002", "U1003"}}, nil
		},
	}

	msgStore := &mockMsgStore{}
	sessStore := &mockSessStore{}
	routeStore := newMockRouteStore()
	uc := NewMessageUsecase(msgStore, sessStore, routeStore, nil)

	groupId := "G3001"
	msg := Message{
		Uuid:        "M1234567890",
		ClientMsgId: "c_group_01",
		SessionId:   groupId,
		SendId:      "U1001",
		ReceiveId:   groupId,
		Type:        int8(msgtype.Text),
		Content:     "hello group",
		SeqId:       42,
		CreatedAt:   time.Now(),
	}

	assert.NotPanics(t, func() {
		uc.dispatchToGroup(context.Background(), msg, "SenderNick", "https://avatar.com/1.png")
	})
}

func TestExecuteGroupFanout_EmptyMembersDoesNotPanic(t *testing.T) {
	oldGroupClient := grpcinfra.GroupClient
	t.Cleanup(func() { grpcinfra.GroupClient = oldGroupClient })

	grpcinfra.GroupClient = &mockGroupClient{
		listMemberIdsFn: func(_ context.Context, in *grouppb.ListGroupMemberIdsRequest) (*grouppb.ListGroupMemberIdsResponse, error) {
			return &grouppb.ListGroupMemberIdsResponse{UserIds: []string{}}, nil
		},
	}

	msgStore := &mockMsgStore{}
	sessStore := &mockSessStore{}
	routeStore := newMockRouteStore()
	uc := NewMessageUsecase(msgStore, sessStore, routeStore, nil)

	task := &GroupFanoutTask{
		GroupId:     "G3003",
		MessageUuid: "M1111111111",
		MemberIds:   []string{},
		Payload:     json.RawMessage(`{"content":"test"}`),
	}

	err := uc.ExecuteGroupFanout(context.Background(), task)
	assert.NoError(t, err)
}

func TestGroupFanoutTask_JsonRoundTrip(t *testing.T) {
	original := GroupFanoutTask{
		GroupId:     "G5555",
		MessageUuid: "M5555555555",
		MemberIds:   []string{"U1", "U2", "U3"},
		Payload:     json.RawMessage(`{"send_id":"U1","content":"ping"}`),
	}

	data, err := json.Marshal(original)
	require.NoError(t, err)

	var restored GroupFanoutTask
	err = json.Unmarshal(data, &restored)
	require.NoError(t, err)

	assert.Equal(t, original.GroupId, restored.GroupId)
	assert.Equal(t, original.MessageUuid, restored.MessageUuid)
	assert.Equal(t, original.MemberIds, restored.MemberIds)
	assert.JSONEq(t, string(original.Payload), string(restored.Payload))
}

func TestExecuteGroupFanout_NilTask(t *testing.T) {
	uc := NewMessageUsecase(&mockMsgStore{}, &mockSessStore{}, newMockRouteStore(), nil)
	assert.NotPanics(t, func() {
		err := uc.ExecuteGroupFanout(context.Background(), nil)
		assert.NoError(t, err)
	})
}
