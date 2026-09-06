package internal

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jellydator/ttlcache/v3"
	_ "modernc.org/sqlite"
)

// Operation 是在单个批量事务中执行的数据库写操作。
type Operation func(*sql.Tx) error

// Store 通过排队的批量写入和内存缓存持久化桥接组和消息映射。
type Store struct {
	// db 是 SQLite 数据库句柄。
	db *sql.DB

	// cache 按平台和房间 ID 缓存桥接组。
	cache *ttlcache.Cache[string, *BridgeGroup]

	// mappings 缓存消息映射，使读取不命中数据库。
	mappings sync.Map

	// operations 是存放待执行写操作的排队通道。
	operations chan Operation

	// stopChan 通知后台工作协程和清理循环退出。
	stopChan chan struct{}

	// waitGroup 跟踪后台工作 goroutine。
	waitGroup sync.WaitGroup
}

// mappingEntry 是单条消息映射的缓存形式。
type mappingEntry struct {
	// id 是最近映射的目标消息 ID。
	id string

	// timestamp 是用于保留清理的写入时间。
	timestamp int64
}

// NewStore 打开 SQLite 数据库，创建表结构并启动后台工作协程。
func NewStore(path string, retentionDays int) (*Store, error) {
	db, err := sql.Open("sqlite", fmt.Sprintf("%s?_journal=WAL&_timeout=5000", path))
	if err != nil {
		return nil, err
	}
	queries := []string{
		`CREATE TABLE IF NOT EXISTS bridges (
			id INTEGER,
			platform TEXT,
			room_id TEXT,
			config TEXT,
			PRIMARY KEY (platform, room_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_bridge_id ON bridges(id)`,
		`CREATE TABLE IF NOT EXISTS mappings (
			src_platform TEXT,
			src_msg_id TEXT,
			dst_platform TEXT,
			dst_msg_id TEXT,
			bridge_id INTEGER,
			timestamp INTEGER,
			PRIMARY KEY (src_platform, src_msg_id, dst_platform, dst_msg_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_mapping_time ON mappings(timestamp)`,
	}
	for _, q := range queries {
		if _, err := db.Exec(q); err != nil {
			db.Close()
			return nil, err
		}
	}
	cache := ttlcache.New(
		ttlcache.WithDisableTouchOnHit[string, *BridgeGroup](),
	)
	store := &Store{
		db:         db,
		cache:      cache,
		operations: make(chan Operation, 2000),
		stopChan:   make(chan struct{}),
	}
	if err := store.preload(); err != nil {
		slog.Warn("Cache Preload Failed", "err", err)
	}
	store.waitGroup.Add(1)
	go store.worker()
	go func() {
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				expireTime := time.Now().Add(time.Duration(-retentionDays) * 24 * time.Hour).Unix()
				store.PushOperation(func(tx *sql.Tx) error {
					_, err := tx.Exec("DELETE FROM mappings WHERE timestamp < ?", expireTime)
					return err
				})
				store.mappings.Range(func(key, value any) bool {
					if value.(mappingEntry).timestamp < expireTime {
						store.mappings.Delete(key)
					}
					return true
				})
			case <-store.stopChan:
				return
			}
		}
	}()
	return store, nil
}

// preload 将数据库中的所有桥接组加载到内存缓存。
func (s *Store) preload() error {
	rows, err := s.db.Query("SELECT id, platform, room_id, config FROM bridges")
	if err != nil {
		return err
	}
	defer rows.Close()
	tempMap := make(map[int64]*BridgeGroup)
	for rows.Next() {
		var id int64
		var p, r, c string
		if err := rows.Scan(&id, &p, &r, &c); err != nil {
			continue
		}
		node := BridgeNode{Platform: p, RoomID: r}
		if c != "" {
			json.Unmarshal([]byte(c), &node.Config)
		}
		if _, ok := tempMap[id]; !ok {
			tempMap[id] = &BridgeGroup{ID: id}
		}
		tempMap[id].Nodes = append(tempMap[id].Nodes, node)
	}
	for _, group := range tempMap {
		for _, node := range group.Nodes {
			s.cache.Set(node.Platform+":"+node.RoomID, group, ttlcache.NoTTL)
		}
	}
	slog.Info("Cache Preloaded", "bridge_count", len(tempMap))
	return nil
}

// Close 刷新待写入操作，等待工作协程结束并关闭数据库。
func (s *Store) Close() error {
	s.cache.Stop()
	close(s.stopChan)
	s.waitGroup.Wait()
	return s.db.Close()
}

// worker 将排队的写操作批量合并为单个事务执行。
func (s *Store) worker() {
	defer s.waitGroup.Done()
	batch := make([]Operation, 0, 100)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	executeBatch := func() {
		if len(batch) == 0 {
			return
		}
		if tx, err := s.db.Begin(); err == nil {
			for _, op := range batch {
				if err := op(tx); err != nil {
					slog.Error("Transaction Execute Failed", "err", err)
				}
			}
			if err := tx.Commit(); err != nil {
				slog.Error("Transaction Commit Failed", "err", err)
			}
		} else {
			slog.Error("Transaction Begin Failed", "err", err)
		}
		batch = batch[:0]
	}
	for {
		select {
		case op := <-s.operations:
			batch = append(batch, op)
			if len(batch) >= 100 {
				executeBatch()
			}
		case <-ticker.C:
			executeBatch()
		case <-s.stopChan:
			executeBatch()
			return
		}
	}
}

// PushOperation 将一个写操作入队以便异步执行。
func (s *Store) PushOperation(op Operation) {
	s.operations <- op
}

// SaveMapping 记录源消息与其目标消息之间的映射。
func (s *Store) SaveMapping(srcPlat, srcMsgID, dstPlat string, dstMsgIDs []string, bridgeID int64) {
	if len(dstMsgIDs) == 0 {
		return
	}
	ts := time.Now().Unix()
	s.mappings.Store(mappingCacheKey(srcPlat, srcMsgID, dstPlat), mappingEntry{id: dstMsgIDs[len(dstMsgIDs)-1], timestamp: ts})
	s.PushOperation(func(tx *sql.Tx) error {
		for _, dstMsgID := range dstMsgIDs {
			_, _ = tx.Exec(
				"INSERT OR IGNORE INTO mappings (src_platform, src_msg_id, dst_platform, dst_msg_id, bridge_id, timestamp) VALUES (?, ?, ?, ?, ?, ?)",
				srcPlat, srcMsgID, dstPlat, dstMsgID, bridgeID, ts,
			)
		}
		return nil
	})
}

// FindMapping 返回由源消息 ID 映射得到的目标消息 ID。
func (s *Store) FindMapping(srcPlat, srcMsgID, dstPlat string) (string, bool) {
	cacheKey := mappingCacheKey(srcPlat, srcMsgID, dstPlat)
	if cached, ok := s.mappings.Load(cacheKey); ok {
		return cached.(mappingEntry).id, true
	}
	var dstMsgID string
	var timestamp int64
	query := func(src, dst string) error {
		return s.db.QueryRow(
			"SELECT dst_msg_id, timestamp FROM mappings WHERE src_platform=? AND src_msg_id=? AND dst_platform=? ORDER BY rowid DESC LIMIT 1",
			src, srcMsgID, dst,
		).Scan(&dstMsgID, &timestamp)
	}
	err := query(srcPlat, dstPlat)
	if err == nil {
		s.mappings.Store(cacheKey, mappingEntry{id: dstMsgID, timestamp: timestamp})
		return dstMsgID, true
	}
	return "", false
}

// mappingCacheKey 为映射三元组构建 sync.Map 的键。
func mappingCacheKey(srcPlat, srcMsgID, dstPlat string) string {
	return srcPlat + "\x00" + srcMsgID + "\x00" + dstPlat
}

// GetBridge 返回某平台房间所属的桥接组。
func (s *Store) GetBridge(platform, roomID string) *BridgeGroup {
	if item := s.cache.Get(platform + ":" + roomID); item != nil {
		return item.Value()
	}
	return nil
}

// CreateBridge 插入新的桥接组并为其每个节点建立缓存。
func (s *Store) CreateBridge(nodes []BridgeNode) (*BridgeGroup, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	bridgeID := time.Now().UnixNano()
	group := &BridgeGroup{ID: bridgeID, Nodes: nodes}
	for _, node := range nodes {
		bytes, _ := json.Marshal(node.Config)
		query := "INSERT INTO bridges (id, platform, room_id, config) VALUES (?, ?, ?, ?)"
		if _, err := tx.Exec(query, bridgeID, node.Platform, node.RoomID, string(bytes)); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for _, node := range nodes {
		s.cache.Set(node.Platform+":"+node.RoomID, group, ttlcache.NoTTL)
	}
	return group, nil
}
