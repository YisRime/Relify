package milky

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"Relify/internal"
)

// init 注册 milky 驱动工厂。
func init() {
	internal.RegisterDriver("milky", NewDriver)
}

// Driver 是 milky 1.3 平台适配器。
type Driver struct {
	// conf 是解析后的驱动配置。
	conf *Config
	// mu 保护驱动状态。
	mu sync.RWMutex
	// client 是 Init 之后的活跃客户端。
	client *Client
	// api 是用于提交事件的核心 API。
	api internal.API
}

// NewDriver 解码配置并校验 API URL。
func NewDriver(properties internal.Properties) (internal.Driver, error) {
	data, err := json.Marshal(properties)
	if err != nil {
		return nil, fmt.Errorf("Milky Config Parsing Failed: %w", err)
	}
	var conf Config
	if err := json.Unmarshal(data, &conf); err != nil {
		return nil, fmt.Errorf("Milky Config Parsing Failed: %w", err)
	}
	conf.normalize()
	if conf.APIURL == "" {
		return nil, fmt.Errorf("Milky API URL Required")
	}
	return &Driver{conf: &conf}, nil
}

// Init 启动事件传输并返回混合路由策略。
func (d *Driver) Init(ctx context.Context, api internal.API) (string, internal.RoutePolicy, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client != nil {
		return "", "", fmt.Errorf("Milky Driver Already Started")
	}
	var client *Client
	client = NewClient(d.conf, func(data []byte) {
		handleEvent(ctx, api, client, data)
	})
	if err := client.Start(ctx); err != nil {
		return "", "", err
	}
	d.client = client
	d.api = api
	return "milky", internal.PolicyMix, nil
}

// Stop 停止传输并清空驱动状态。
func (d *Driver) Stop(ctx context.Context) error {
	d.mu.Lock()
	client := d.client
	d.client = nil
	d.api = nil
	d.mu.Unlock()
	if client == nil {
		return nil
	}
	return client.Close(ctx)
}

// Send 将事件转发到 milky 发送路径。
func (d *Driver) Send(ctx context.Context, node *internal.BridgeNode, event *internal.Event) ([]internal.SendResult, error) {
	d.mu.RLock()
	client, api := d.client, d.api
	d.mu.RUnlock()
	if client == nil {
		return nil, fmt.Errorf("Milky Driver Not Started")
	}
	return sendEvent(ctx, client, api, node, event)
}

// GetUserInfo 查询 QQ 账号的用户资料。
func (d *Driver) GetUserInfo(ctx context.Context, userID string) (*internal.Sender, error) {
	client, err := d.activeClient()
	if err != nil {
		return nil, err
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(userID, "p:"), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("Milky User ID Invalid: %s", userID)
	}
	var profile struct {
		Nickname string `json:"nickname"`
		Remark   string `json:"remark"`
	}
	if err := client.Call(ctx, "get_user_profile", map[string]any{"user_id": id}, &profile); err != nil {
		return nil, err
	}
	name := firstNonEmpty(profile.Remark, profile.Nickname, userID)
	return &internal.Sender{
		ID:     strconv.FormatInt(id, 10),
		Name:   name,
		Type:   internal.SenderUser,
		Avatar: qqAvatar(id),
	}, nil
}

// GetRoomInfo 查询群信息或推导好友会话名称。
func (d *Driver) GetRoomInfo(ctx context.Context, roomID string) (*internal.RoomInfo, error) {
	client, err := d.activeClient()
	if err != nil {
		return nil, err
	}
	scene, peerID, err := parseRoomID(roomID)
	if err != nil {
		return nil, err
	}
	if scene == sceneFriend {
		user, err := d.GetUserInfo(ctx, strconv.FormatInt(peerID, 10))
		if err != nil {
			return nil, err
		}
		return &internal.RoomInfo{ID: roomID, Name: user.Name, Avatar: user.Avatar}, nil
	}
	if scene != sceneGroup {
		return &internal.RoomInfo{ID: roomID, Name: roomID}, nil
	}
	var result struct {
		Group struct {
			GroupID     int64  `json:"group_id"`
			GroupName   string `json:"group_name"`
			Description string `json:"description"`
		} `json:"group"`
	}
	if err := client.Call(ctx, "get_group_info", map[string]any{"group_id": peerID, "no_cache": false}, &result); err != nil {
		return nil, err
	}
	return &internal.RoomInfo{
		ID:     roomID,
		Name:   firstNonEmpty(result.Group.GroupName, roomID),
		Avatar: groupAvatar(peerID),
		Topic:  result.Group.Description,
	}, nil
}

// CreateRoom 返回配置的中心房间或给定房间 ID。
func (d *Driver) CreateRoom(_ context.Context, info *internal.RoomInfo) (string, error) {
	if d.conf.HubChat != "" {
		return d.conf.HubChat, nil
	}
	if info != nil && info.ID != "" {
		return info.ID, nil
	}
	return "", fmt.Errorf("Milky Hub Chat Not Configured")
}

// activeClient 在读锁下返回活跃客户端。
func (d *Driver) activeClient() (*Client, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.client == nil {
		return nil, fmt.Errorf("Milky Driver Not Started")
	}
	return d.client, nil
}

// qqAvatar 构造用户 QQ 头像 URL。
func qqAvatar(userID int64) string {
	return fmt.Sprintf("https://q1.qlogo.cn/g?b=qq&nk=%d&s=640", userID)
}

// groupAvatar 构造 QQ 群头像 URL。
func groupAvatar(groupID int64) string {
	return fmt.Sprintf("https://p.qlogo.cn/gh/%d/%d/640", groupID, groupID)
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
