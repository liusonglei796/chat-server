# chat-server 设计模式适用性审查

> 扫描日期：2026-12-09
> 范围：`internal/infra`、`internal/middleware`、`pkg`、6 个微服务（`user` / `friendship` / `group` / `message` / `connector` / `cdc`）约 15.7k 行生产代码。
> 方法：逐文件通读，不依赖关键词抽样。本文先做分析，后按「确认是 bug」的条目逐项修复，修复记录见文末第七节。

---

## 一、结论速览

项目架构成熟度高于一般 Go 微服务：Wire DI、Option 函数式选项、泛型幂等、CQRS 读模型、三级并发扇出、32 分片锁都是成熟实现。**真正值得改的短板集中在两类**：

1. **依赖边界**：biz 层穿透到 infra 的全局变量/全局函数（约 25 处），Wire 只管到 Store 层就停了。
2. **规则不收敛**：同一语义的状态/权限/分页/身份判断散落 4~30 处，且彼此不一致（已发现 5 处实际 bug 或语义冲突）。

| 优先级 | 位置 | 适合模式 | 收益 | 风险 |
|---|---|---|---|---|
| P0 | `grpc_client` 全局 client + 各 biz 层直调 | Proxy + Adapter + DIP | 高 | 高（触及 ~25 调用点） |
| P0 | 好友申请 / 群申请两条平行链路 | Template Method + 泛型 | 高 | 中 |
| P0 | `fsStatus` 4 处判断语义矛盾 | Strategy / Specification | 高（修 bug） | 低（需产品确认） |
| P0 | 分页归一化 30+ 处、阈值不一 | 共享 Value Object | 高（修 bug） | 低 |
| P0 | 身份兜底 15+ 处 + 鉴权漏判 | Chain of Responsibility | 高（修漏洞） | 低 |
| P1 | `SessionEventHandler.Handle` 103 行 switch | Registry + Strategy + Observer | 中高 | 中低 |
| P1 | 推送通知 3 套实现 | Facade + Observer | 中高 | 中 |
| P1 | `GetMessageListRespond` 4 处组装 | Factory | 中高（防漏字段） | 极低 |
| P1 | 好友关系 int8 契约与枚举冲突 | Value Object | 中高（防踩坑） | 低 |
| P1 | 群权限校验 6 处 | Specification / Policy | 中 | 低 |
| P1 | 乐观锁「盲写+回捞」重复 6 处 | 通用 CAS 组件（模板方法） | 中 | 中 |
| P1 | WS action if 链 / 消息类型 switch | Registry + Command | 中 | 中 |
| P2 | 事件记录方法族、DTO 转换、Session/ID 构造 | Factory / 泛型 | 低 | 极低 |
| 不改 | `connroute.Router`、`idempotency.Store`、Kratos 中间件链、Nginx | 已是对应模式 | — | — |

---

## 二、按设计模式分类的机会点

### 2.1 代理模式（Proxy）/ 依赖倒置

**最值得改的一处。**

现状是 `internal/infra/grpc_client/client.go:42-49` 的 5 个包级可变全局变量：

```go
var (
	UserClient       userpb.UserServiceClient
	AuthClient       authpb.AuthServiceClient
	FriendshipClient friendshippb.FriendshipServiceClient
	GroupClient      grouppb.GroupServiceClient
	MessageClient    messagepb.MessageServiceClient
)
```

 biz 层直接调用包级函数，全项目约 25 处：

| 服务 | 文件 | 行号 |
|---|---|---|
| message | `biz/message.go` | 102, 180, 291, 302, 323, 397, 540 |
| message | `biz/session.go` | 68, 98, 123, 132, 170, 187, 221, 235, 364, 405, 581 |
| message | `biz/group_fanout.go` | 44, 125 |
| connector | `biz/user_conn.go` | 300, 348 |
| friendship | `biz/apply.go` | 39, 244 |
| friendship | `biz/query.go` | 42, 81, 93 |
| group | `biz/apply.go` | 247 |
| group | `biz/member.go` | 90 |

连带后果：测试必须靠「存旧值 → 替换全局 → `t.Cleanup` 还原」：

```go
// app/message_service/internal/biz/service_test.go:1032-1038
oldUserClient := grpcinfra.UserClient
oldFriendshipClient := grpcinfra.FriendshipClient
grpcinfra.UserClient = &mockUserClient{status: 0}
grpcinfra.FriendshipClient = &mockFriendshipClient{status: 1}
t.Cleanup(func() { grpcinfra.UserClient = oldUserClient; ... })
```

并行测试必然互相污染。同类问题还有 4 处「函数字段注入」：`pushToConnectorFn`（friendship/apply.go:27）、`pushRecallNotify` / `pushToConnector`（message.go:42-44）、`batchPushToConnector`（group_fanout.go:31）、`PublishFunc`（cdc/handler.go:53）——都是 DI 的劣化版。

**建议形态**：在 biz 包定义领域端口，infra 侧写 adapter，Wire 注入；代理层叠加缓存/降级。

```go
type UserDirectory interface {
	GetStatus(ctx, userId) (int8, error)
	BatchGetPublicInfo(ctx, userIds) ([]*userpb.PublicUserInfo, error)
}
type RelationChecker interface {
	CheckFriendship(ctx, userId, friendId) (int8, error)
}
type GroupDirectory interface {
	IsMember(ctx, groupId, userId) (bool, error)
	ListMemberIds(ctx, groupId) ([]string, error)
}
```

**额外收益**：`GetUserStatus` / `ListGroupMemberIds` / `GetGroupDetail` 是读多写少、可容忍短暂陈旧的查询，代理层加 TTL 缓存可直接削掉大量跨服务 RPC。特别是 `hydrateGroupSessions`（session.go:401-439）逐个调 `GetGroupDetail`，20 个群会话 = 20 次 gRPC，缓存代理能显著缓解这个 N+1。

**成本**：3 个 PR 渐进（UserDirectory → RelationChecker → GroupDirectory），约 2400 行测试需同步从全局替换改为接口注入。

---

### 2.2 模板方法（Template Method）/ 泛型

#### A. 好友申请与群申请：两条几乎逐行同构的链路

`app/friendship_service/internal/biz/apply.go`（374 行）与 `app/group_service/internal/biz/apply.go`（421 行）结构完全平行：

| 环节 | 好友 | 群组 |
|---|---|---|
| 申请入口（幂等 action 闭包） | `ApplyFriend:30-103` | `ApplyGroup:27-211` |
| 申请列表（分页 + 批量取用户 + 建 map + 组装） | `GetFriendApplyList:174-224` | `GetGroupApplyList:214-276` |
| 通过（CheckTransition + CAS + 事务 + 冲突归因） | `PassFriendApply:227-290` | `PassGroupApply:279-334` |
| 拒绝 / 拉黑 | `transitionFriendApplyWithoutEstablish:318-345` | `transitionGroupApplyWithoutJoin:346-377` |
| CAS 冲突归因（5 分支 switch） | `resolveFriendApplyCASConflict:347-373` | `resolveGroupApplyCASConflict:394-420` |
| 写入事件 | `notifyFriendApplyPassed:293-306` | （群侧无通知） |

两者连 `applysm.CheckTransition` / `ResolveCASConflict` 的调用方式都一样。这是最典型的模板方法场景：**骨架统一，差异注入**。

建议抽到公共包（如 `pkg/applyflow`）：

```go
type ApplySpec[A any] struct {
	Operation   string
	FindApply   func(ctx, applicant, target string) (*A, error)
	TargetOf    func(*A) string
	StatusOf    func(*A) int8
	VersionOf   func(*A) int32
	OnApproved  func(ctx, ...) error
	Errors      ApplyErrors   // 各服务的 PB 错误构造器
}
```

收益：约 200 行重复代码收敛；未来新增申请类型（如加群邀请、好友推荐）只写一个 spec。风险：跨服务抽公共包会引入 pb 类型耦合，建议 Errors 用函数注入而非直接引用 pb。

#### B. 幂等 action 闭包重复 4 次

`ApplyFriend:31-86`、`ApplyGroup:28-194`、`Register:92-133`、`CreateGroup:20-68` 都是同一形态：

```go
action := func(execCtx context.Context) (T, error) { ... }
if req.ClientToken != "" && uc.idempStore != nil {
	_, _, err := idempotency.ExecuteJSON(ctx, uc.idempStore, userID, "Xxx", req.ClientToken, func(execCtx context.Context) (*xxxResp, error) {
		if _, aErr := action(execCtx); aErr != nil { return nil, aErr }
		return &xxxResp{Status: "ok"}, nil
	})
	return err
}
_, err := action(ctx)
return err
```

`idempotency.ExecuteJSON[T]` 已经泛型化了存储层，但「可选幂等包装」这层还是 4 份样板。可在 `ExecuteJSON` 之上加 `ExecuteOptional`，用 `clientToken == "" || store == nil` 直接执行闭包的快速路径。

#### C. 查询方法族同构

- `session.go:291-354`：`GetUserSessionList` / `GetGroupSessionList` / `GetUserSessionListCursor` / `GetGroupSessionListCursor`，仅 `"U"`/`"G"` 与 hydrate 函数不同。
- `message.go:94-210`：`GetMessageList` / `GetGroupMessageList` / `GetMessageListCursor` / `GetGroupMessageListCursor`，权限校验 + 分页 + 查询 + 错误映射 + hydrate 五段式。

8 个方法约 18 行 → 5 行，可净减 ~100 行。建议分批做，先 session 四兄弟。

#### D. hydrate 三兄弟

`message.go:532-575`、`session.go:356-399`、`session.go:401-439` 都是「收集 key → 批量取 → 建 map → 组装 DTO」。可抽泛型 `hydrateByKey`。**顺带暴露 `hydrateGroupSessions` 的 N+1 问题**（见 2.1）。

---

### 2.3 状态模式 / 状态机（State / State Machine）

项目已有 `pkg/applysm/state_machine.go`——一个纯领域状态机（不依赖 pb/DB），提供 `CheckTransition` / `ResolveCASConflict` / `NormalizePagination`。好友与群申请都在用，用得对。

但**好友关系状态**走的是另一套：`friendship/relation.go:14-24` 的 `statusTransitionSpec`，用配置化的 expected/target 双向跃迁：

```go
type statusTransitionSpec struct {
	selfExpected, selfTarget int8
	otherExpected, otherTarget int8
	notFoundErr func() error
	invalidCurErr func(cur *Friendship) error
	...
}
```

`BlockFriend` / `UnblockFriend` 通过它调 `casTransitionStatus`（按字典序加锁 + Write-First + Read-on-Failure）。这其实已经是**策略模式 + 状态机**的雏形，实现质量高。

**问题在于两套状态机没有统一**：申请状态机在 `pkg/applysm`，好友状态机在 biz 内部，消息撤回状态（`message.go:213-273`）又是一套手写校验。三者都是「CAS + 状态合法性 + 冲突归因」，概念一致但实现三次。

建议：抽一个通用 `casTransition` 组件（CAS 原语 + 冲突归因），保留各自的状态表作为 Strategy 注入。不必强行合成一个状态机——它们的领域语义确实不同。

**消息撤回**的重复校验值得单独修（`message.go:213-273`）：3 条规则（发送者、2 分钟窗口、已撤回）在首次校验和二次回查里各写一遍。抽 `validateRecallable(msg, userId) error` 即可，撤回窗口 `2*time.Minute` 提常量。注意两处 `Type == Recall` 返回 `nil` 但语义不同（幂等成功 vs 已撤回），需用 sentinel error 区分。

---

### 2.4 策略模式 / 规格模式（Strategy / Specification）—— 语义冲突高发区

#### A. `fsStatus` 四处判断语义互相矛盾

对外契约定义在 `friendship/query.go:119-149`：`0=非好友 1=正常 2=我拉黑对方 3=被对方拉黑 4=被单向删除`。消费方判断：

| 状态 | 发消息 `message.go:312` | 发起会话 `session.go:179` | 查历史 `message.go:107` | 建会话 `session.go:128` |
|---|---|---|---|---|
| 0 | 拒绝 | 拒绝 | 拒绝 | 拒绝 |
| 1 | 放行 | 放行 | 放行 | 放行 |
| 2 | **放行**（微信同款特权） | **拒绝** | **拒绝** | **拒绝** |
| 3 | 拒绝 | 拒绝 | 拒绝 | 拒绝 |
| 4 | 拒绝 | **放行（漏判）** | 拒绝 | 拒绝 |

复核结论：状态 2 的差异是**有意设计**——`message.go:314` 有注释「微信同款特权放行」，功能需求文档也有对应契约；发消息允许、发起新会话拒绝。状态 4 在 `session.go:179-185` 漏判则是真 bug：放行后 `CreateSession` 仍会因 `fsStatus != 1` 拒绝，调用方收到自相矛盾的判断结果。

**枚举与对外契约是两套编码**：`pkg/enum/friendship/friendship_status/friendship_status.go` 定义的是 `0=NORMAL, 1=BLOCKED_BY, 2=BLOCKED`，与上面的对外契约数值语义完全不同。审查时误以为该枚举无生产引用，实际上 `relation.go` / `query.go` / `friendship.go` 及大量测试都在用，**不能修改数值**，否则破坏存量数据与状态跃迁。真正的风险是两套编码混淆，已在枚举文件中补充完整映射注释。

建议：用 Strategy/Specification 把「状态 → 允许/拒绝 + 原因」收敛为显式策略表，并把契约值定义为强类型常量（与内部枚举分属两个类型，彻底隔离）。

```go
type RelationPolicy interface { AllowSend(fs FriendshipRelation) error }
```

收益：4 处判断收敛、状态 4 漏判自然暴露、枚举歧义消除。**这是行为变更，需产品确认状态 2/4 的期望语义。**

#### B. 用户禁用状态错误码不一致

同一 `user_status.DISABLE` 在 4 处返回 3 种错误码：

- `message.go:296` → `ErrorForbidden` (403)
- `session.go:83` → `ErrorUserNotFound` (404)
- `session.go:115` → `ErrorInvalidParam` (400)
- `session.go:228` → `ErrorInvalidParam` (400)

客户端无法统一处理。抽 Policy 统一，但错误码变化需版本协商。

#### C. 群权限校验 6 处

`member.go:131-141`（移除成员）、`member.go:182-192`（禁言）、`apply.go:225-227`（查看申请）、`apply.go:379-392`（审批申请）、`group.go:245-255`（改群信息）都是：

```go
member, err := uc.memberStore.FindByGroupAndUser(ctx, groupId, operatorId)
if kerrors.IsNotFound(err) { return ErrorForbidden("你不是该群成员") }
if member.Role < 2 { return ErrorForbidden("你没有...权限") }
```

角色阈值 `2` 是魔法数字（1 普通 / 2 管理员 / 3 群主），且错误文案各异。建议 Specification：

```go
type GroupPolicy interface {
	CanApprove(ctx, groupId, uid) error
	CanRemoveMember(ctx, groupId, uid) error
	CanMute(ctx, groupId, uid) error
	CanEditInfo(ctx, groupId, uid) error
}
```

#### D. 群状态校验 3 处

`apply.go:41-46`、`apply.go:284-289`、`group.go:185-187` 重复 `DISMISS` / `DISABLE` 判断，可并入同一 Policy。

#### E. 消息类型分发的 switch

`message.go:625-648` 按 `Text` / `File` 分支，每个 case 都重复 `Create` + 错误映射。类型白名单（当前 `default: 不支持`）可用 Registry 显式化——注意 `msgtype` 里有 `KickNotification = 99` 但发送链路完全不处理，Registry 能让「哪些类型可上行」一目了然。

---

### 2.5 注册表 + 策略（Registry + Strategy）

#### A. `SessionEventHandler.Handle` 103 行 switch

`session.go:585-687`，7 个 case 全部是「unmarshal → 业务副作用 → pushNotice」三段式：

```go
case event.EventGroupCreated:
	var e event.GroupCreatedEvent
	if err := json.Unmarshal(payload, &e); err != nil { return err }
	if err := h.createGroupSession(ctx, e.GroupId, e.OwnerId); err != nil { return err }
	h.pushNotice(ctx, e.OwnerId, "GRP_CREATE", map[string]interface{}{...})
	return nil
```

问题：未知 eventType 静默 `return nil`（第 686 行），事件丢失不可观测；业务副作用与推送通知耦合。

建议泛型 Registry（项目已在 `ExecuteJSON` 用过泛型）：

```go
type EventHandler[T any] func(ctx context.Context, e T) error
type registry struct{ handlers map[string]func(context.Context, []byte) error }
func (r *registry) Register[T any](eventType string, h EventHandler[T]) { ... }
```

`Handle` 从 103 行降到 ~10 行；未知事件统一告警；通知改 Observer 解耦。

#### B. connector WS action 分发

`user_conn.go:257-367` 的 `HandleUserMessageTaskWithProducer` 是 ping → sync → chat 的 if 链（110 行），且 ping 检测有两套实现：字节级 `isPingPayload`（:31-39，硬编码 3 种排版）与反序列化后 `frame.IsAction("ping")`（:270），二者不一致。

建议 Registry + Command：`map[string]frameHandler`，未命中走默认 chat handler。

⚠️ **关键约束**：`user_conn.go:201-207` 的注释明确要求「必须在 ReadPump 专属协程串行处理，严禁投递给协程池，否则同一连接消息乱序进 Kafka」。重构必须保持同步调用链，不能引入异步 dispatch。

#### C. CDC binlog 列解析

`cdc/handler.go:91-101` 逐列 `switch col.Name` 映射到 4 个索引。收益低（表结构固定），可保留；若未来支持多表事件，改成列映射注册表更合适。

---

### 2.6 责任链（Chain of Responsibility）

#### A. 身份提取链重复且不一致

`middleware/kratos.go:107-144` 的 `ExtractTrustedUserID` 是 5 级回退（JWT Claims → Bearer → X-User-Id → metadata → context）；`connector/http.go:63-98` 的 `extractWsUserID` 是 4 级回退（Authorization → Sec-WebSocket-Protocol → query token → X-User-Id）。两者语义相近但实现独立。

此外 service 层有 15 处「请求字段为空 → 回退 trusted → 拒绝未登录」的重复：

```go
// message_service/internal/service/message.go:200-207 等 12 处
ownerId := req.OwnerId
if ownerId == "" { ownerId = extractTrustedUserID(ctx) }
if ownerId == "" { return nil, messagepb.ErrorUnauthorized("请先登录") }
```

**已发现 bug**：`GetUserSessionList`（:250-254）与 `GetGroupSessionList`（:265-269）缺少最后的 `if ownerId == ""` 拒绝，未登录且 `owner_id` 为空时会以空字符串查库，而其他 10 个方法都返回 401。

建议：抽 `requireActor(ctx, requested) (string, error)` 统一（最轻量形态，不需要模式类）；身份来源本身用责任链：`[]IdentityExtractor`，可独立测试、可按部署条件启用。

**安全提示**：`extractWsUserID` 第 4 级 `X-User-Id` 无条件回退，注释称「受信网关透传」，但 connector 的 `:8000` 若直接暴露，客户端可伪造身份。是否禁用需确认部署拓扑。

#### B. 幂等键提取链

`middleware/kratos.go:66-88` 的 3 级提取（Idempotency-Key → X-Idempotency-Key → metadata）也可并入同一责任链组件，与身份提取共用抽象。

---

### 2.7 工厂方法（Factory）/ 构建器

#### A. 消息响应 DTO 4 处组装，已出现不一致

`message.go:557-572`、`message.go:578-593`、`message.go:688-703`、`group_fanout.go:51-66` 各自逐字组装 14 字段的 `GetMessageListRespond`：

```go
rspList = append(rspList, GetMessageListRespond{
	MessageUuid: msg.Uuid, ClientMsgId: msg.ClientMsgId,
	SendId: msg.SendId, SendName: sendName, SendAvatar: sendAvatar,
	... // 14 个字段
	CreatedAt: msg.CreatedAt.Format("2006-01-02 15:04:05"),
})
```

`echoReplayToSender` 的 `SeqId` 来源与其余三处不同，`hydrateMessages` 与 `dispatchToUser` 的 `FileType/FileName` 顺序相反。字段一旦新增（如已读回执），4 处必漏。

建议 `NewMessageRespond(msg, sendName, sendAvatar)` 工厂函数 + 时间格式常量。净减 ~50 行，风险极低。差异部分（`echoReplayToSender`）用单独构造函数保留。

#### B. Session 构造 4 处

`session.go:91-95, 516-520, 534-538, 704-708` 都手工拼 `"S" + snowflake`；且只有 `CreateSession` 显式设 `CreatedAt = time.Now()`，其余 3 处留零值依赖 GORM 自动填充——行为不一致。抽 `NewSession(ownerId, peerId)`。

#### C. 事件记录方法族

`group/usecase.go:93-140` 的 5 个 `recordXxxEvent`（created/joined/dismissed/left/removed）结构相同：marshal payload → 调 `recordOutboxEvent`。friendship 侧也有 2 个（`friendship.go:77-93`）。可用泛型工厂，但收益低（~30 行）。

#### D. 用户 ID 生成

`auth.go:98` 用 `"U" + UnixMilli()`，而项目其他实体都用 snowflake（`U/S/G/A/M` 前缀 + `GenerateIDString()`）。这不是设计模式问题，但同一工厂覆盖可避免 ID 碰撞风险（同一毫秒注册两个用户会撞主键）。建议纳入 ID 工厂统一。

---

### 2.8 观察者（Observer）

#### A. 推送通知三套实现

| 位置 | 形态 | 差异 |
|---|---|---|
| `message.go:379-408` `trySendBack` | 单用户 | 有 5s 超时、失败清路由 |
| `session.go:571-582` `pushNotice` | 单用户 | **无超时、无清路由、无 nil 检查** |
| `group_fanout.go:89-145` `Execute` | 批量 | 有清路由、三级并发 |

三处都是 `connRouter.Enabled() → Lookup → Push → (可选) UnbindIfMatchAsync`。建议统一 `Notifier` 接口（Facade），清理逻辑用 Option 控制以保留现有语义差异；未来加离线推送/回执/审计只需新增 Observer 实现。

#### B. `OnClose` 只有单订阅者

`user_conn.go:47` 的 `OnClose func(c *UserConn)` 只挂了一个回调（hub 的 `UnregisterClient`）。未来加审计/互踢通知需改成 `[]func(*UserConn)` 或事件总线。当前不是问题，但属于「预留不足」。

---

### 2.9 装饰器（Decorator）

**已用得很好的部分**：

- `connroute.Router`：Option + nil-safe Null Object，所有公开方法首行 `if !r.Enabled() { return }`。
- `idempotency.ExecuteJSON[T]`：泛型 + `database.GetDB(ctx, r.db)` 事务感知。
- `snowflake.InitFromDB`：Option + DB 租约 + `hashSlotOffset` 分片冲突规避。
- `dberr.WrapDBError` / `IsDuplicateKey`：MySQL 错误码适配层。

**可加装饰器的地方**：跨服务调用代理的缓存/降级（见 2.1）；Kafka producer 的本地兜底（见下）。

---

## 三、其他值得注意的共性模式

### 3.1 「盲写 + 失败回捞」重复 6 处

这是一个明确的通用模式，值得抽成组件：

```go
ok, err := store.CAS(...)        // Write-First，省去前置 SELECT
if !ok {
	cur := store.Find(...)        // Read-on-Failure，精准归因
	return classify(cur)          // 幂等 OK / 冲突 / 不存在 / 目标不匹配
}
```

出现在：
- `friendship/relation.go:142-172`（双向好友状态 CAS）
- `friendship/apply.go:119-141`（重复申请 upsert）
- `group/apply.go:77-101, 116-138`（重复申请 upsert）
- `group/group.go:279-306`（UpdateWithVersion 冲突但字段一致 → 幂等自愈）
- `message.go:718-728`（撤回二次回查）

建议抽「CAS 冲突归因器」，与 2.3 的状态机组件合并考虑。

### 3.2 批量加载器（DataLoader）缺失

`hydrateGroupSessions` 的 N+1 已提及。此外 `friendship/query.go:81,93`（`GetUserStatus` + `GetPublicUserInfo` 两次独立 RPC）、`group/member.go:90`（批量取用户信息）都指向同一需求：**统一的批量用户/群信息加载器**，带请求内缓存。这是代理模式在数据层的应用，比逐点优化更有价值。

### 3.3 Kafka 生产者降级

`IncomingMessageProducer`（`connector/internal/data/producer.go`）已有接口但只有单一实现，Kafka 挂了就是 fail-fast 回 error 帧（`user_conn.go:328-341`）。若要加「Kafka 不可用 → 降级直连 message_service gRPC」或「本地幂等去重」，代理模式是标准解法。

---

## 四、不建议引入设计模式的地方

| 位置 | 原因 |
|---|---|
| `internal/infra/connroute/router.go` | 已是 Option + Interface + Null Object，再套代理只增加间接度 |
| `internal/infra/idempotency` | `Store` 接口已有 GormStore / MemoryStore 双实现，`ExecuteJSON` 已泛型化 |
| `internal/middleware/kratos.go` 的中间件链 | Kratos 中间件本身就是 Chain of Responsibility，代理模式在此重复抽象 |
| `internal/infra/grpc_client` 的 `dialEndpoint` | retry + circuitbreaker + budget 已由拦截器链覆盖，不要再用代理包一层 |
| Nginx 边缘网关 | 网络层反向代理，与 Go 设计模式的 Proxy 不是同一概念 |
| 数据库连接池 / Redis 池 | 已是 Pool 模式，无需改动 |
| `cdc/handler.go` 的列解析 switch | 表结构固定，收益低于成本 |
| `data/message.go:229-232` 的方言 if | 项目已定 MySQL，SQLite 仅单测使用；新增方言时再做 Strategy |

---

## 五、落地建议

### 第一批：低风险高收益，可立即做

1. `NewMessageRespond` 工厂（消除 4 处 14 字段组装）
2. `requireActor` 统一鉴权兜底（顺带修 2 处未登录漏判）
3. 分页归一化提公共函数（顺带补齐 service 层上限校验）
4. `NewSession` / ID 工厂
5. 打通 `NewConnHub` 的 opts（`server.go:22` 丢弃了参数）
6. 删除死代码 `connector.go:19,29-31` 的类型别名和无调用方构造器
7. 消息撤回校验抽 `validateRecallable`

### 第二批：需产品/运维确认的行为变更

8. `fsStatus` 策略表 + DISABLE 错误码统一（确认状态 2/4 语义、错误码版本）
9. WS token 责任链（确认 `X-User-Id` 信任边界与部署拓扑）
10. `PushMessage` 改 `TrySend`（`connector.go:34-73`，当前背压丢包时仍返回 `Success: true`）

### 第三批：结构性重构

11. biz 层端口接口 + Proxy 适配（分 3 个 PR）
12. 好友/群申请链路模板方法抽取
13. `SessionEventHandler` 事件 Registry + Observer 通知统一
14. CAS 冲突归因组件 + 状态机整合
15. WS action Registry / 消息类型 Registry

### 明确不做

- 方言 Strategy（收益低）
- 对已有 Option / Repository / 中间件链再套代理

---

## 六、已用对的模式清单

| 模式 | 位置 | 评价 |
|---|---|---|
| Wire DI | 各服务 `cmd/server/wire.go`、`biz/biz.go` | ✅ ProviderSet 分层清晰；但 DI 只到 Store 层，未覆盖跨服务客户端 |
| Option 函数式选项 | `connroute/router.go:49-101`、`idempotency.go:77-93`、`snowflake.go:123-165` | ✅ 默认值集中、nil option 安全、可注入时钟做确定性测试 |
| Repository | `biz/biz.go` 各 Store 接口 + data 实现 | ✅ biz 只依赖接口；⚠️ 接口偏大（部分方法仅测试 stub 使用） |
| 泛型 | `idempotency.ExecuteJSON[T]` | ✅ 样板收敛得好 |
| Fan-out/Fan-in | `group_fanout.go:114-143, 179-199` | ✅ 三级并发模型（信号量背压 → errgroup 查路由 → WaitGroup 推送）设计精良 |
| 分片锁 | `conn_manager.go:10-126` | ✅ 32 分片 + FNV-1a + 引用相等防误删 |
| Null Object | `connroute.Router.Enabled()` | ✅ 全链路 nil-safe |
| CQRS 读模型 | `SessionEventHandler` + outbox 投影 | ✅ 架构层面对；⚠️ switch 实现方式该重构 |
| 状态机 | `pkg/applysm/state_machine.go` | ✅ 纯领域、无框架依赖，好友/群申请共用 |
| 策略化 CAS | `friendship/relation.go:14-24` | ✅ 双向跃迁配置化，按字典序加锁防死锁 |
| Adapter | Kratos service 层、dberr | ✅ 标准做法 |

---

## 七、bug 修复记录（2026-12-09 复核后）

以下为审查中确认的实际 bug，已直接修复；其余「建议」项仍保持待办。

| # | 问题 | 修改文件 | 处理 |
|---|---|---|---|
| 1 | `CheckOpenSessionAllowed` 漏判 fsStatus=4，放行后 `CreateSession` 又拒绝 | `app/message_service/internal/biz/session.go` | 补 `case 4`，改为显式 switch 并注释状态 2 的设计意图 |
| 2 | `GetUserSessionList` / `GetGroupSessionList` 未登录时用空 ownerId 查库 | `app/message_service/internal/service/message.go` | 补 401 拒绝 |
| 3 | `GetMessages` 的 pageSize 无上限：data 层 >100 回落到 50，但 `HasMore` 按客户端传入值判断 | `app/message_service/internal/service/message.go`、`internal/data/message.go` | 新增 `normalizePageSize`（20/100），5 处统一；data 层默认值 50→20 |
| 4 | 用户 DISABLE 在 4 处返回 403/404/400 三种错误码 | `app/message_service/internal/biz/session.go` | 统一为 `ErrorForbidden`(403) |
| 5 | `PushMessage` 用 `SafeSend` 吞掉失败，背压丢包仍回 `Success: true` | `app/connector/internal/service/connector.go` | 改用 `TrySend`，失败如实回传 |
| 6 | 用户 UUID 用 `UnixMilli`，同毫秒注册撞主键 | `app/user_service/internal/biz/auth.go` | 改用 `snowflake.GenerateIDString()`，与其他实体一致 |
| 7 | 内部状态枚举与对外契约编码混淆 | `pkg/enum/friendship/friendship_status/friendship_status.go` | 补映射注释，不改数值 |

### 未改动的「疑似问题」及原因

- **状态 2 在发消息放行、发起会话拒绝**：有意设计，微信同款单向发信特权，代码与文档均有说明。
- **service 层部分分页未做上限校验**：biz 层已统一归一化（`<1 或 >100 → 20`），不构成 bug；本次仅在 service 层补齐以消除 `GetMessages` 的 `HasMore` 误判。
- **`X-User-Id` 无条件信任**：属于部署拓扑与信任边界问题，需确认 Nginx 是否剥离该头，不在本次代码修复范围。
