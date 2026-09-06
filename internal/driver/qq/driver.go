package qq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"Relify/internal"
)

const (
	// roomGroup 群聊房间 ID 的前缀。
	roomGroup = "grp:"
	// roomC2C 单聊房间 ID 的前缀。
	roomC2C = "c2c:"
	// roomGuild 频道房间 ID 的前缀。
	roomGuild = "ch:"
	// roomDM 频道私信房间 ID 的前缀。
	roomDM = "dm:"
)

// init 注册 QQ 驱动工厂。
func init() { internal.RegisterDriver("qq", NewDriver) }

// Driver 是 QQ 官方机器人平台适配器。
type Driver struct {
	// cfg 是解析后的驱动配置。
	cfg *Config
	// api 是提交事件所用的核心 API。
	api internal.API
	// client 是 Init 后的活跃客户端。
	client *Client

	// mu 保护驱动状态。
	mu sync.RWMutex
	// wg 跟踪网关 goroutine。
	wg sync.WaitGroup
	// cancel 取消服务上下文。
	cancel context.CancelFunc
	// stopDone 在停止的驱动完全排空后关闭。
	stopDone chan struct{}
}

// NewDriver 解码配置属性并校验应用凭据。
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
	if cfg.AppID == "" || cfg.AppSecret == "" {
		return nil, errors.New("QQ App Credentials Required")
	}
	return &Driver{cfg: cfg}, nil
}

// Init 获取机器人身份并启动网关。
func (d *Driver) Init(ctx context.Context, api internal.API) (string, internal.RoutePolicy, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client != nil || d.stopDone != nil {
		return "", "", errors.New("QQ Driver Already Started")
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	var client *Client
	client = NewClient(d.cfg, func(eventType string, data json.RawMessage) {
		handleEvent(serviceCtx, api, client, eventType, data)
	})
	d.api, d.client, d.cancel = api, client, cancel
	fetchCtx, fetchCancel := context.WithTimeout(serviceCtx, 10*time.Second)
	if _, err := client.FetchBotID(fetchCtx); err != nil {
		slog.Warn("[QQ]Bot ID Fetch Failed", "err", err)
	}
	fetchCancel()

	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		if err := client.StartGateway(serviceCtx); err != nil {
			slog.Error("[QQ]Gateway Start Failed", "err", err)
		}
	}()
	return "qq", internal.PolicyMix, nil
}

// Stop 停止网关并等待后台 goroutine 结束。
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

// Send 将事件转发到 QQ 发送路径。
func (d *Driver) Send(ctx context.Context, node *internal.BridgeNode, event *internal.Event) ([]internal.SendResult, error) {
	d.mu.RLock()
	client, api := d.client, d.api
	d.mu.RUnlock()
	if client == nil {
		return nil, errors.New("QQ Driver Not Started")
	}
	if node == nil || node.RoomID == "" {
		return nil, errors.New("QQ Target Room Empty")
	}
	return sendEvent(ctx, client, api, node.RoomID, event)
}

// GetUserInfo 返回最小化的发送者信息，并标记机器人身份。
func (d *Driver) GetUserInfo(ctx context.Context, userID string) (*internal.Sender, error) {
	client := d.currentClient()
	if client == nil {
		return nil, errors.New("QQ Driver Not Started")
	}
	senderType := internal.SenderUser
	if userID != "" && userID == client.BotID() {
		senderType = internal.SenderBot
	}
	return &internal.Sender{ID: userID, Name: userID, Type: senderType}, nil
}

// GetRoomInfo 查询频道名称，失败时回退为原始 ID。
func (d *Driver) GetRoomInfo(ctx context.Context, roomID string) (*internal.RoomInfo, error) {
	client := d.currentClient()
	if client == nil {
		return nil, errors.New("QQ Driver Not Started")
	}
	if kind := roomKind(roomID); kind == roomGuild || kind == roomDM {
		var channel struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Topic string `json:"topic"`
		}
		if err := client.Call(ctx, http.MethodGet, "/channels/"+strings.TrimPrefix(roomID, kind), nil, &channel); err == nil && channel.Name != "" {
			return &internal.RoomInfo{ID: roomID, Name: channel.Name, Topic: channel.Topic}, nil
		}
	}
	return &internal.RoomInfo{ID: roomID, Name: roomID}, nil
}

// CreateRoom 返回规范化后的 hub 房间或给定房间 ID。
func (d *Driver) CreateRoom(_ context.Context, info *internal.RoomInfo) (string, error) {
	if d.cfg.HubChat != "" {
		return normalizeHub(d.cfg.HubChat, d.cfg.HubChatType), nil
	}
	if info != nil && info.ID != "" {
		return info.ID, nil
	}
	return "", fmt.Errorf("QQ HubChat Not Configured")
}

// normalizeHub 按配置的 hub 类型添加房间前缀。
func normalizeHub(hub, hubType string) string {
	if hub == "" {
		return ""
	}
	for _, prefix := range []string{roomGroup, roomC2C, roomGuild, roomDM} {
		if strings.HasPrefix(hub, prefix) {
			return hub
		}
	}
	switch hubType {
	case "c2c":
		return roomC2C + hub
	case "guild":
		return roomGuild + hub
	default:
		return roomGroup + hub
	}
}

// currentClient 在读锁下返回活跃客户端。
func (d *Driver) currentClient() *Client {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.client
}
