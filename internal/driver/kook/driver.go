package kook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"Relify/internal"
)

// init 注册 kook 驱动工厂。
func init() { internal.RegisterDriver("kook", NewDriver) }

// Driver 是 kook 平台适配器。
type Driver struct {
	// cfg 是解析后的驱动配置。
	cfg *Config
	// api 是用于提交事件的核心 API。
	api internal.API
	// client 是 Init 后的活跃客户端。
	client *Client

	// mu 保护驱动状态。
	mu sync.RWMutex
	// wg 跟踪网关协程。
	wg sync.WaitGroup
	// cancel 取消服务上下文。
	cancel context.CancelFunc
	// stopDone 在已停止的驱动完全排空后关闭。
	stopDone chan struct{}
}

// NewDriver 解码配置并校验令牌。
func NewDriver(props internal.Properties) (internal.Driver, error) {
	buf, err := json.Marshal(props)
	if err != nil {
		return nil, err
	}
	cfg := &Config{IgnoreBots: true}
	if err = json.Unmarshal(buf, cfg); err != nil {
		return nil, err
	}
	cfg.normalize()
	if cfg.Token == "" {
		return nil, errors.New("Kook Token Required")
	}
	return &Driver{cfg: cfg}, nil
}

// Init 获取机器人身份并启动网关。
func (d *Driver) Init(ctx context.Context, api internal.API) (string, internal.RoutePolicy, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client != nil || d.stopDone != nil {
		return "", "", errors.New("Kook Driver Already Started")
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	var client *Client
	client = NewClient(d.cfg, func(data json.RawMessage) {
		handleEvent(serviceCtx, api, client, data)
	})
	d.api, d.client, d.cancel = api, client, cancel
	fetchCtx, fetchCancel := context.WithTimeout(serviceCtx, 10*time.Second)
	if _, err := client.FetchBotID(fetchCtx); err != nil {
		slog.Warn("[KOOK]Bot ID Fetch Failed", "err", err)
	}
	fetchCancel()
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		if err := client.StartGateway(serviceCtx); err != nil {
			slog.Error("[KOOK]Gateway Start Failed", "err", err)
		}
	}()
	return "kook", internal.PolicyMix, nil
}

// Stop 停止网关并等待后台协程结束。
func (d *Driver) Stop(ctx context.Context) error {
	d.mu.Lock()
	client, cancel := d.client, d.cancel
	if client == nil {
		done := d.stopDone
		d.mu.Unlock()
		if done == nil {
			return nil
		}
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	d.client, d.cancel, d.api = nil, nil, nil
	done := make(chan struct{})
	d.stopDone = done
	d.mu.Unlock()
	cancel()
	closeErr := client.Close(ctx)
	go func() {
		d.wg.Wait()
		d.mu.Lock()
		if d.stopDone == done {
			d.stopDone = nil
		}
		d.mu.Unlock()
		close(done)
	}()
	select {
	case <-done:
		return closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Send 将事件转发到 kook 发送路径。
func (d *Driver) Send(ctx context.Context, node *internal.BridgeNode, event *internal.Event) ([]internal.SendResult, error) {
	d.mu.RLock()
	client, api := d.client, d.api
	d.mu.RUnlock()
	if client == nil {
		return nil, errors.New("Kook Driver Not Started")
	}
	if node == nil || node.RoomID == "" {
		return nil, errors.New("Kook Target Room Empty")
	}
	return sendEvent(ctx, client, api, node.RoomID, event)
}

// GetUserInfo 查询用户视图，失败时回退为原始 ID。
func (d *Driver) GetUserInfo(ctx context.Context, userID string) (*internal.Sender, error) {
	client := d.currentClient()
	if client == nil {
		return nil, errors.New("Kook Driver Not Started")
	}
	var user UserInfo
	if err := client.Call(ctx, http.MethodGet, "/user/view", map[string]any{"user_id": userID}, &user); err != nil {
		return &internal.Sender{ID: userID, Name: userID, Type: internal.SenderUser}, nil
	}
	name := firstNonEmpty(user.Nickname, user.Username, userID)
	senderType := internal.SenderUser
	if user.Bot {
		senderType = internal.SenderBot
	}
	return &internal.Sender{ID: user.ID, Name: name, Type: senderType, Avatar: user.Avatar}, nil
}

// GetRoomInfo 查询频道视图，失败时回退为原始 ID。
func (d *Driver) GetRoomInfo(ctx context.Context, roomID string) (*internal.RoomInfo, error) {
	client := d.currentClient()
	if client == nil {
		return nil, errors.New("Kook Driver Not Started")
	}
	var channel struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Topic string `json:"topic"`
		Type  int    `json:"type"`
	}
	if err := client.Call(ctx, http.MethodGet, "/channel/view", map[string]any{"target_id": roomID}, &channel); err != nil {
		return &internal.RoomInfo{ID: roomID, Name: roomID}, nil
	}
	return &internal.RoomInfo{
		ID:    firstNonEmpty(channel.ID, roomID),
		Name:  firstNonEmpty(channel.Name, roomID),
		Topic: channel.Topic,
	}, nil
}

// CreateRoom 返回配置的中心频道或给定的房间 ID。
func (d *Driver) CreateRoom(_ context.Context, info *internal.RoomInfo) (string, error) {
	if d.cfg.HubChat != "" {
		return d.cfg.HubChat, nil
	}
	if info != nil && info.ID != "" {
		return info.ID, nil
	}
	return "", fmt.Errorf("Kook Hub Chat Not Configured")
}

// currentClient 在读锁下返回活跃客户端。
func (d *Driver) currentClient() *Client {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.client
}

// firstNonEmpty 返回第一个非空字符串，否则返回空字符串。
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
