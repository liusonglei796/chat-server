package biz

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"

	"chat_server/internal/infra/connroute"
	grpcinfra "chat_server/internal/infra/grpc_client"
	"chat_server/internal/infra/logger"
)

type GroupFanoutTask struct {
	GroupId     string          `json:"group_id"`
	MessageUuid string          `json:"message_uuid"`
	MemberIds   []string        `json:"member_ids,omitempty"`
	Payload     json.RawMessage `json:"payload"`
}

type GroupFanout struct {
	connRouter           *connroute.Router
	sem                  *semaphore.Weighted
	pushToConnectorUsers func(ctx context.Context, connAddr string, targetUserIds []string, messageUuid string, payload []byte) ([]string, error)
}

func NewGroupFanout(routeStore connroute.Store) *GroupFanout {
	return &GroupFanout{
		connRouter: connroute.New(routeStore),
		sem:        semaphore.NewWeighted(defaultGroupFanoutConcurrency),
	}
}

func (f *GroupFanout) GetGroupMemberIds(ctx context.Context, groupId string) ([]string, error) {
	return grpcinfra.ListGroupMemberIds(ctx, groupId)
}

func (f *GroupFanout) Dispatch(ctx context.Context, message Message, sendName, originalAvatar string) {
	messageRsp := GetMessageListRespond{
		MessageUuid: message.Uuid,
		ClientMsgId: message.ClientMsgId,
		SendId:      message.SendId,
		SendName:    sendName,
		SendAvatar:  originalAvatar,
		ReceiveId:   message.ReceiveId,
		Type:        message.Type,
		Content:     message.Content,
		Url:         message.Url,
		FileSize:    message.FileSize,
		FileName:    message.FileName,
		FileType:    message.FileType,
		SeqId:       message.SeqId,
		CreatedAt:   message.CreatedAt.Format("2006-01-02 15:04:05"),
	}
	jsonMessage, _ := json.Marshal(messageRsp)

	memberIds, err := f.GetGroupMemberIds(ctx, message.ReceiveId)
	if err != nil {
		logger.FromContext(ctx).Warn("get group members in dispatchToGroup error",
			zap.String("groupId", message.ReceiveId),
			zap.Error(err),
		)
		return
	}
	if len(memberIds) == 0 {
		return
	}

	fanoutCtx := context.Background()
	if ctx != nil {
		fanoutCtx = context.WithoutCancel(ctx)
	}
	go f.fanoutGroupMessage(fanoutCtx, memberIds, message.Uuid, jsonMessage)
}

func (f *GroupFanout) Execute(ctx context.Context, task *GroupFanoutTask) error {
	if task == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	memberIds := task.MemberIds
	if len(memberIds) == 0 && task.GroupId != "" {
		var err error
		memberIds, err = f.GetGroupMemberIds(ctx, task.GroupId)
		if err != nil {
			return err
		}
	}
	if len(memberIds) == 0 {
		return nil
	}

	targetsByConnector := f.ResolveConnectorTargets(ctx, memberIds)
	if len(targetsByConnector) == 0 {
		return nil
	}

	var wg sync.WaitGroup
	for connAddr, userIds := range targetsByConnector {
		wg.Add(1)
		go func(connAddr string, userIds []string) {
			defer wg.Done()

			pushCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()

			pushUsersFn := f.pushToConnectorUsers
			if pushUsersFn == nil {
				pushUsersFn = grpcinfra.PushToConnectorUsers
			}
			failedUserIds, err := pushUsersFn(pushCtx, connAddr, userIds, task.MessageUuid, task.Payload)
			if err != nil {
				logger.FromContext(pushCtx).Warn("push message to connector users failed",
					zap.String("connectorAddr", connAddr),
					zap.Int("users", len(userIds)),
					zap.Error(err),
				)
				f.clearConnectorRoutes(connAddr, userIds)
				return
			}

			if len(failedUserIds) > 0 {
				f.clearConnectorRoutes(connAddr, failedUserIds)
			}
		}(connAddr, userIds)
	}
	wg.Wait()
	return nil
}

func (f *GroupFanout) fanoutGroupMessage(ctx context.Context, memberIds []string, msgUuid string, payload []byte) {
	if f.sem != nil && !f.sem.TryAcquire(1) {
		logger.FromContext(ctx).Warn("group fanout rejected by global concurrency limit",
			zap.Int("members", len(memberIds)),
			zap.String("messageUuid", msgUuid),
		)
		return
	}
	if f.sem != nil {
		defer f.sem.Release(1)
	}

	task := &GroupFanoutTask{
		MessageUuid: msgUuid,
		MemberIds:   memberIds,
		Payload:     payload,
	}
	_ = f.Execute(ctx, task)
}

func (f *GroupFanout) ResolveConnectorTargets(ctx context.Context, memberIds []string) map[string][]string {
	targets := make(map[string][]string)
	if f == nil || !f.connRouter.Enabled() {
		return targets
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var mu sync.Mutex
	g := new(errgroup.Group)
	g.SetLimit(groupMemberLookupConcurrency)

	lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	for _, uid := range memberIds {
		g.Go(func() error {
			connAddr, err := f.connRouter.Lookup(lookupCtx, uid)
			if err != nil || connAddr == "" {
				return nil
			}
			mu.Lock()
			targets[connAddr] = append(targets[connAddr], uid)
			mu.Unlock()
			return nil
		})
	}
	_ = g.Wait()
	return targets
}

func (f *GroupFanout) clearConnectorRoutes(connAddr string, userIds []string) {
	if f == nil || !f.connRouter.Enabled() {
		return
	}
	f.connRouter.UnbindBatchIfMatchAsync(connAddr, userIds)
}

func (m *MessageUsecase) getGroupMemberIds(ctx context.Context, groupId string) ([]string, error) {
	return m.ensureGroupFanout().GetGroupMemberIds(ctx, groupId)
}

func (m *MessageUsecase) dispatchToGroup(ctx context.Context, message Message, sendName, originalAvatar string) {
	m.ensureGroupFanout().Dispatch(ctx, message, sendName, originalAvatar)
}

func (m *MessageUsecase) ExecuteGroupFanout(ctx context.Context, task *GroupFanoutTask) error {
	return m.ensureGroupFanout().Execute(ctx, task)
}

func (m *MessageUsecase) resolveConnectorTargets(ctx context.Context, memberIds []string) map[string][]string {
	return m.ensureGroupFanout().ResolveConnectorTargets(ctx, memberIds)
}
