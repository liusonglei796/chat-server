package biz

import (
	"hash/fnv"
	"sync"
	"sync/atomic"
)

const ShardCount = 32

type ConnShard struct {
	sync.RWMutex
	conns   map[string]*UserConn
	pending map[string]int
}

type ConnManager struct {
	shards      [ShardCount]*ConnShard
	onlineCount atomic.Int64
}

func NewConnManager() *ConnManager {
	cm := &ConnManager{}
	for i := 0; i < ShardCount; i++ {
		cm.shards[i] = &ConnShard{
			conns:   make(map[string]*UserConn),
			pending: make(map[string]int),
		}
	}
	return cm
}

func (cm *ConnManager) getShard(userId string) *ConnShard {
	h := fnv.New32a()
	_, _ = h.Write([]byte(userId))
	return cm.shards[h.Sum32()%ShardCount]
}

func (cm *ConnManager) Get(userId string) *UserConn {
	shard := cm.getShard(userId)
	shard.RLock()
	defer shard.RUnlock()
	return shard.conns[userId]
}

func (cm *ConnManager) BeginRegister(userId string) {
	shard := cm.getShard(userId)
	shard.Lock()
	shard.pending[userId]++
	shard.Unlock()
}

func (cm *ConnManager) EndRegister(userId string) {
	shard := cm.getShard(userId)
	shard.Lock()
	if n := shard.pending[userId] - 1; n <= 0 {
		delete(shard.pending, userId)
	} else {
		shard.pending[userId] = n
	}
	shard.Unlock()
}

func (cm *ConnManager) HasPendingRegister(userId string) bool {
	shard := cm.getShard(userId)
	shard.RLock()
	defer shard.RUnlock()
	return shard.pending[userId] > 0
}

func (cm *ConnManager) Store(userId string, conn *UserConn) {
	_ = cm.Swap(userId, conn)
}

func (cm *ConnManager) Swap(userId string, conn *UserConn) *UserConn {
	shard := cm.getShard(userId)
	shard.Lock()
	prev, exists := shard.conns[userId]
	shard.conns[userId] = conn
	shard.Unlock()

	if !exists {
		cm.onlineCount.Add(1)
	}
	return prev
}

func (cm *ConnManager) Delete(userId string) {
	shard := cm.getShard(userId)
	shard.Lock()
	_, exists := shard.conns[userId]
	if exists {
		delete(shard.conns, userId)
	}
	shard.Unlock()

	if exists {
		cm.onlineCount.Add(-1)
	}
}

func (cm *ConnManager) DeleteIfMatch(userId string, target *UserConn) bool {
	if target == nil {
		return false
	}
	shard := cm.getShard(userId)
	shard.Lock()
	cur, exists := shard.conns[userId]
	removed := exists && cur == target
	if removed {
		delete(shard.conns, userId)
	}
	shard.Unlock()

	if removed {
		cm.onlineCount.Add(-1)
	}
	return removed
}

func (cm *ConnManager) Load(userId string) (*UserConn, bool) {
	conn := cm.Get(userId)
	return conn, conn != nil
}

func (cm *ConnManager) Count() int64 {
	return cm.onlineCount.Load()
}

func (cm *ConnManager) Range(f func(userId string, conn *UserConn) bool) {
	for i := 0; i < ShardCount; i++ {
		shard := cm.shards[i]
		shard.RLock()
		for uid, conn := range shard.conns {
			if !f(uid, conn) {
				shard.RUnlock()
				return
			}
		}
		shard.RUnlock()
	}
}
