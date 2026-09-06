package internal

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jellydator/ttlcache/v3"
	"golang.org/x/sync/singleflight"
)

// Router 在平台之间路由规范化事件并管理自动桥接。
type Router struct {
	// config 是应用配置。
	config *Config

	// registry 将平台 ID 解析为驱动。
	registry *Registry

	// store 持久化并缓存桥接组和消息映射。
	store *Store

	// sf 合并对同一房间的并发建桥请求。
	sf singleflight.Group

	// echoCache 记录最近转发过的消息 ID，以打断回声循环。
	echoCache *ttlcache.Cache[string, int64]

	// eventPool 回收 Event 对象，用于出站分发副本。
	eventPool sync.Pool

	// workerSem 限制并发分发 goroutine 的数量。
	workerSem chan struct{}
}

// NewRouter 构建带有五分钟回声缓存和事件池的路由器。
func NewRouter(cfg *Config, reg *Registry, s *Store) *Router {
	cache := ttlcache.New(
		ttlcache.WithTTL[string, int64](5*time.Minute),
		ttlcache.WithDisableTouchOnHit[string, int64](),
	)
	go cache.Start()
	router := &Router{
		config:    cfg,
		registry:  reg,
		store:     s,
		echoCache: cache,
		eventPool: sync.Pool{
			New: func() any { return &Event{} },
		},
		workerSem: make(chan struct{}, 1000),
	}
	return router
}

// Stop 停止回声缓存的后台工作协程。
func (r *Router) Stop() {
	if r.echoCache != nil {
		r.echoCache.Stop()
	}
}

// FindMapping 查找由源消息 ID 映射得到的目标消息 ID。
func (r *Router) FindMapping(srcPlat, srcMsg, dstPlat string) (string, bool) {
	return r.store.FindMapping(srcPlat, srcMsg, dstPlat)
}

// Receive 是过滤回声、解析桥接并分发事件的入口。
func (r *Router) Receive(ctx context.Context, event *Event) {
	senderID := ""
	if event.Sender != nil {
		senderID = event.Sender.ID
	}
	slog.Debug("Message Received",
		"platform", event.Platform,
		"room", event.RoomID,
		"sender", senderID,
		"type", event.Type,
		"msg_id", event.ID,
		"segments", len(event.Segments),
	)
	if item := r.echoCache.Get(event.Platform + ":" + event.ID); item != nil {
		slog.Debug("Echo Filtered", "platform", event.Platform, "msg_id", event.ID)
		return
	}
	group := r.store.GetBridge(event.Platform, event.RoomID)
	if group == nil {
		srcDriver, ok := r.registry.GetDriver(event.Platform)
		if !ok {
			return
		}
		var err error
		if group, err = r.MatchAndBridge(ctx, event, srcDriver); err != nil {
			slog.Warn("Bridge Create Failed", "platform", event.Platform, "room", event.RoomID, "err", err)
			return
		}
	}
	if group == nil {
		return
	}
	var wg sync.WaitGroup
	for _, node := range group.Nodes {
		if node.Platform == event.Platform {
			continue
		}
		if drv, ok := r.registry.GetDriver(node.Platform); ok {
			wg.Add(1)
			r.workerSem <- struct{}{}
			go func(n BridgeNode, d Driver) {
				defer func() {
					<-r.workerSem
					wg.Done()
				}()
				r.Dispatch(ctx, d, event, &n, group.ID)
			}(node, drv)
		}
	}
	wg.Wait()
}

// MatchAndBridge 为房间创建桥接组，遵循 hub 和 mesh 拓扑。
func (r *Router) MatchAndBridge(ctx context.Context, event *Event, srcDriver Driver) (*BridgeGroup, error) {
	if r.config.Mode == "hub" && event.Platform == r.config.Hub {
		return nil, nil
	}
	key := event.Platform + ":" + event.RoomID
	result, err, _ := r.sf.Do(key, func() (any, error) {
		if group := r.store.GetBridge(event.Platform, event.RoomID); group != nil {
			return group, nil
		}
		roomInfo, _ := srcDriver.GetRoomInfo(ctx, event.RoomID)
		if roomInfo == nil {
			roomInfo = &RoomInfo{Name: event.RoomID}
		}
		nodes := []BridgeNode{{Platform: event.Platform, RoomID: event.RoomID}}
		var targetPlatforms []string
		if r.config.Mode == "hub" {
			targetPlatforms = []string{r.config.Hub}
		} else {
			for name := range r.registry.GetAllDrivers() {
				if name != event.Platform {
					targetPlatforms = append(targetPlatforms, name)
				}
			}
		}
		for _, targetName := range targetPlatforms {
			destDriver, ok := r.registry.GetDriver(targetName)
			if !ok {
				continue
			}
			var targetRoomID string
			var err error
			if r.registry.GetRoutePolicy(targetName) == PolicyMix {
				targetRoomID, err = destDriver.CreateRoom(ctx, nil)
			} else {
				targetRoomID, err = destDriver.CreateRoom(ctx, &RoomInfo{
					Name:   fmt.Sprintf("[%s]%s", event.Platform, roomInfo.Name),
					Avatar: roomInfo.Avatar,
					Topic:  "Relify Bridge",
				})
			}
			if err != nil {
				continue
			}
			nodes = append(nodes, BridgeNode{Platform: targetName, RoomID: targetRoomID})
		}
		if len(nodes) < 2 {
			return nil, fmt.Errorf("No Available Platform")
		}
		bridge, err := r.store.CreateBridge(nodes)
		if err != nil {
			return nil, err
		}
		slog.Info("Bridge Created", "platform", event.Platform, "room", event.RoomID, "bridge_id", bridge.ID)
		return bridge, nil
	})
	if err != nil {
		return nil, err
	}
	return result.(*BridgeGroup), nil
}

// Dispatch 将一个事件发送到目标节点，并记录生成的 ID 映射。
func (r *Router) Dispatch(ctx context.Context, destDriver Driver, srcEvent *Event, node *BridgeNode, bridgeID int64) {
	outEvent := r.eventPool.Get().(*Event)
	defer func() {
		outEvent.Reset()
		r.eventPool.Put(outEvent)
	}()
	r.copyEvent(srcEvent, outEvent)
	results, err := destDriver.Send(ctx, node, outEvent)
	if err != nil {
		slog.Warn("Message Dispatch Failed", "err", err, "target", node.Platform, "room", node.RoomID)
		return
	}
	var newIDs []string
	for _, res := range results {
		if res.Error == nil && res.MsgID != "" {
			newIDs = append(newIDs, res.MsgID)
			if res.MappingID != "" {
				r.store.SaveMapping(srcEvent.Platform, res.MappingID, node.Platform, []string{res.MsgID}, bridgeID)
			}
		} else if res.Error != nil {
			slog.Debug("Segment Send Failed", "target", node.Platform, "err", res.Error)
		}
	}
	if len(newIDs) == 0 {
		return
	}
	if srcEvent.Type == TypeMessage {
		messageIDs := make([]string, 0, len(results))
		for _, res := range results {
			if res.Error == nil && res.MsgID != "" && res.MappingID == "" {
				messageIDs = append(messageIDs, res.MsgID)
			}
		}
		if len(messageIDs) > 0 {
			r.store.SaveMapping(srcEvent.Platform, srcEvent.ID, node.Platform, messageIDs, bridgeID)
		}
	}
	slog.Debug("Event Dispatched",
		"to_platform", node.Platform,
		"to_room", node.RoomID,
		"new_ids", newIDs,
	)
	now := time.Now().Unix()
	for _, nid := range newIDs {
		r.echoCache.Set(node.Platform+":"+nid, now, ttlcache.DefaultTTL)
	}
}

// copyEvent 将源事件深拷贝到池化事件中，以便隔离分发。
func (r *Router) copyEvent(src *Event, dst *Event) {
	dst.ID = src.ID
	dst.Type = src.Type
	dst.Time = src.Time
	dst.Platform = src.Platform
	dst.RoomID = src.RoomID
	dst.RefID = src.RefID
	if src.Sender != nil {
		dst.Sender = &Sender{
			ID:     src.Sender.ID,
			Name:   src.Sender.Name,
			Type:   src.Sender.Type,
			Avatar: src.Sender.Avatar,
		}
		if len(src.Sender.Role) > 0 {
			dst.Sender.Role = make(Properties, len(src.Sender.Role))
			for k, v := range src.Sender.Role {
				dst.Sender.Role[k] = v
			}
		}
	}
	if len(src.Segments) > 0 {
		if cap(dst.Segments) < len(src.Segments) {
			dst.Segments = make([]Segment, len(src.Segments))
		} else {
			dst.Segments = dst.Segments[:len(src.Segments)]
		}
		for i, s := range src.Segments {
			dSeg := Segment{
				Type: s.Type,
				ID:   s.ID,
				Text: s.Text,
			}
			if s.File != nil {
				dSeg.File = &FileInfo{
					ID:       s.File.ID,
					URL:      s.File.URL,
					Name:     s.File.Name,
					MimeType: s.File.MimeType,
					Size:     s.File.Size,
					Duration: s.File.Duration,
					Width:    s.File.Width,
					Height:   s.File.Height,
				}
			}
			if len(s.Extra) > 0 {
				dSeg.Extra = make(Properties, len(s.Extra))
				for k, v := range s.Extra {
					dSeg.Extra[k] = v
				}
			}
			dst.Segments[i] = dSeg
		}
	} else {
		dst.Segments = dst.Segments[:0]
	}
	if len(src.Extra) > 0 {
		dst.Extra = make(Properties, len(src.Extra))
		for k, v := range src.Extra {
			dst.Extra[k] = v
		}
	}
}
