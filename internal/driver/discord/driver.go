package discord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"

	"Relify/internal"
)

// init 注册 discord 驱动工厂。
func init() { internal.RegisterDriver("discord", NewDriver) }

// Driver 是 discord 平台适配器。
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
		return nil, errors.New("Discord Token Required")
	}
	return &Driver{cfg: cfg}, nil
}

// Init 启动网关并返回混合路由策略。
func (d *Driver) Init(ctx context.Context, api internal.API) (string, internal.RoutePolicy, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client != nil || d.stopDone != nil {
		return "", "", errors.New("Discord Driver Already Started")
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	var client *Client
	client = NewClient(d.cfg, func(eventType string, data json.RawMessage) {
		handleDispatch(serviceCtx, api, client, eventType, data)
	})
	d.api, d.client, d.cancel = api, client, cancel
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		if err := client.StartGateway(serviceCtx); err != nil {
			slog.Error("[Discord]Gateway Start Failed", "err", err)
		}
	}()
	return "discord", internal.PolicyMix, nil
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

// Send 将事件转发到 discord 发送路径。
func (d *Driver) Send(ctx context.Context, node *internal.BridgeNode, event *internal.Event) ([]internal.SendResult, error) {
	d.mu.RLock()
	client, api := d.client, d.api
	d.mu.RUnlock()
	if client == nil {
		return nil, errors.New("Discord Driver Not Started")
	}
	if node == nil || node.RoomID == "" {
		return nil, errors.New("Discord Target Room Empty")
	}
	return sendEvent(ctx, client, api, node.RoomID, event)
}

// GetUserInfo 查询用户接口，失败时回退为原始 ID。
func (d *Driver) GetUserInfo(ctx context.Context, userID string) (*internal.Sender, error) {
	client := d.currentClient()
	if client == nil {
		return nil, errors.New("Discord Driver Not Started")
	}
	var user User
	if err := client.Call(ctx, http.MethodGet, "/users/"+userID, nil, &user); err != nil {
		return &internal.Sender{ID: userID, Name: userID, Type: internal.SenderUser}, nil
	}
	return &internal.Sender{
		ID:     user.ID,
		Name:   firstNonEmpty(user.GlobalName, user.Username, userID),
		Type:   senderType(user.Bot),
		Avatar: user.AvatarURL(),
	}, nil
}

// GetRoomInfo 查询频道接口，失败时回退为原始 ID。
func (d *Driver) GetRoomInfo(ctx context.Context, roomID string) (*internal.RoomInfo, error) {
	client := d.currentClient()
	if client == nil {
		return nil, errors.New("Discord Driver Not Started")
	}
	var channel struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Topic string `json:"topic"`
		Type  int    `json:"type"`
	}
	if err := client.Call(ctx, http.MethodGet, "/channels/"+roomID, nil, &channel); err != nil {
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
	return "", fmt.Errorf("Discord Hub Chat Not Configured")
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
