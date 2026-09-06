package onebot

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"

	"Relify/internal"
)

// init 注册 OneBot 驱动工厂。
func init() {
	internal.RegisterDriver("onebot", NewDriver)
}

// Driver 是 OneBot v11 平台适配器。
type Driver struct {
	// conf 是解析后的驱动配置。
	conf *Config
	// cli 是 Init 后的活跃客户端。
	cli *Client
	// api 是提交事件所用的核心 API。
	api internal.API
	// mu 保护客户端与 API 引用。
	mu sync.RWMutex
}

// NewDriver 解码配置属性并校验地址。
func NewDriver(props internal.Properties) (internal.Driver, error) {
	var conf Config
	raw, err := json.Marshal(props)
	if err != nil {
		return nil, fmt.Errorf("OneBot Config Parsing Failed: %w", err)
	}
	if err := json.Unmarshal(raw, &conf); err != nil {
		return nil, fmt.Errorf("OneBot Config Parsing Failed: %w", err)
	}
	if conf.Address == "" {
		return nil, fmt.Errorf("OneBot Address Required")
	}
	return &Driver{conf: &conf}, nil
}

// Init 连接客户端并返回混列路由策略。
func (d *Driver) Init(ctx context.Context, api internal.API) (string, internal.RoutePolicy, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cli != nil {
		return "", "", fmt.Errorf("OneBot Driver Already Started")
	}
	var client *Client
	client = NewClient(d.conf, func(data []byte) {
		handleEvent(ctx, api, client, data)
	})

	if err := client.Connect(ctx); err != nil {
		client.Close()
		return "", "", err
	}
	d.api = api
	d.cli = client

	return "onebot", internal.PolicyMix, nil
}

// Stop 关闭客户端并清空驱动状态。
func (d *Driver) Stop(_ context.Context) error {
	d.mu.Lock()
	client := d.cli
	d.cli = nil
	d.mu.Unlock()
	if client != nil {
		client.Close()
	}
	return nil
}

// Send 将事件转发到 OneBot 发送路径。
func (d *Driver) Send(ctx context.Context, node *internal.BridgeNode, evt *internal.Event) ([]internal.SendResult, error) {
	d.mu.RLock()
	client, api := d.cli, d.api
	d.mu.RUnlock()
	if client == nil {
		return nil, fmt.Errorf("OneBot Driver Not Started")
	}
	return sendEvent(ctx, client, api, node, evt)
}

// GetUserInfo 查询陌生人信息，失败时回退为 QQ 头像 URL。
func (d *Driver) GetUserInfo(ctx context.Context, userID string) (*internal.Sender, error) {
	d.mu.RLock()
	client := d.cli
	d.mu.RUnlock()
	if client == nil {
		return nil, fmt.Errorf("OneBot Driver Not Started")
	}
	uid, err := strconv.ParseInt(userID, 10, 64)
	if err != nil {
		return &internal.Sender{ID: userID, Name: userID, Type: internal.SenderUser}, nil
	}
	data, err := client.Call(ctx, "get_stranger_info", map[string]any{"user_id": uid})
	if err != nil {
		slog.Warn("[OneBot]User Info Query Failed", "user_id", userID, "err", err)
		return &internal.Sender{
			ID:     userID,
			Name:   fmt.Sprintf("User_%s", userID),
			Type:   internal.SenderUser,
			Avatar: fmt.Sprintf("https://q1.qlogo.cn/g?b=qq&nk=%s&s=640", userID),
		}, nil
	}
	var res struct {
		Data struct {
			Nickname string `json:"nickname"`
			UserID   int64  `json:"user_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(data, &res)
	return &internal.Sender{
		ID:     strconv.FormatInt(res.Data.UserID, 10),
		Name:   res.Data.Nickname,
		Type:   internal.SenderUser,
		Avatar: fmt.Sprintf("https://q1.qlogo.cn/g?b=qq&nk=%d&s=640", res.Data.UserID),
	}, nil
}

// GetRoomInfo 查询群信息或推导私聊名称。
func (d *Driver) GetRoomInfo(ctx context.Context, roomID string) (*internal.RoomInfo, error) {
	if strings.HasPrefix(roomID, "p:") {
		uid := strings.TrimPrefix(roomID, "p:")
		user, err := d.GetUserInfo(ctx, uid)
		if err != nil {
			return &internal.RoomInfo{ID: roomID, Name: uid}, nil
		}
		return &internal.RoomInfo{ID: roomID, Name: user.Name, Avatar: user.Avatar}, nil
	}
	gid, err := strconv.ParseInt(roomID, 10, 64)
	if err != nil {
		return &internal.RoomInfo{ID: roomID, Name: roomID}, nil
	}
	d.mu.RLock()
	client := d.cli
	d.mu.RUnlock()
	if client == nil {
		return nil, fmt.Errorf("OneBot Driver Not Started")
	}
	data, err := client.Call(ctx, "get_group_info", map[string]any{"group_id": gid})
	if err != nil {
		return &internal.RoomInfo{ID: roomID, Name: fmt.Sprintf("Group_%s", roomID)}, nil
	}
	var res struct {
		Data struct {
			Name string `json:"group_name"`
		} `json:"data"`
	}
	_ = json.Unmarshal(data, &res)
	return &internal.RoomInfo{
		ID:     roomID,
		Name:   res.Data.Name,
		Avatar: fmt.Sprintf("https://p.qlogo.cn/gh/%s/%s/640", roomID, roomID),
	}, nil
}

// CreateRoom 返回给定房间 ID 或配置的 hub 房间。
func (d *Driver) CreateRoom(_ context.Context, info *internal.RoomInfo) (string, error) {
	if info != nil && info.ID != "" {
		return info.ID, nil
	}
	if d.conf.HubChat != "" {
		return d.conf.HubChat, nil
	}
	return "", fmt.Errorf("OneBot HubChat Not Configured")
}
