package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"Relify/internal"
)

// init 注册 telegram 驱动工厂。
func init() { internal.RegisterDriver("telegram", NewDriver) }

// Config 是 telegram 驱动的配置。
type Config struct {
	// Token 是 BotFather 签发的机器人令牌。
	Token string `json:"token" yaml:"token"`
	// APIURL 是 Bot API 基础地址，可替换为本地服务器。
	APIURL string `json:"api_url" yaml:"api_url"`
	// HubChat 是混合模式的枢纽聊天 ID。
	HubChat string `json:"hub_chat" yaml:"hub_chat"`
	// PollTimeout 是 getUpdates 长轮询超时时间（秒）。
	PollTimeout int `json:"poll_timeout" yaml:"poll_timeout"`
}

// Driver 是 telegram 平台适配器。
type Driver struct {
	// cfg 是解析后的驱动配置。
	cfg *Config
	// api 是用于提交事件的核心 API。
	api internal.API
	// client 是 Init 之后处于活跃状态的客户端。
	client *Client
	// mu 保护驱动状态。
	mu sync.RWMutex
	// cancel 取消服务上下文。
	cancel context.CancelFunc
	// wg 跟踪轮询协程。
	wg sync.WaitGroup
	// stopDone 在驱动完全停止后关闭。
	stopDone chan struct{}
}

// NewDriver 解码属性、钳制轮询超时并校验令牌。
func NewDriver(props internal.Properties) (internal.Driver, error) {
	b, err := json.Marshal(props)
	if err != nil {
		return nil, err
	}
	c := &Config{PollTimeout: 30}
	if err = json.Unmarshal(b, c); err != nil {
		return nil, err
	}
	if c.APIURL == "" {
		c.APIURL = "https://api.telegram.org"
	}
	if c.PollTimeout <= 0 {
		c.PollTimeout = 30
	} else if c.PollTimeout > 50 {
		c.PollTimeout = 50
	}
	if c.Token == "" {
		return nil, fmt.Errorf("Telegram Token Required")
	}
	return &Driver{cfg: c}, nil
}

// Init 启动轮询循环并返回混合路由策略。
func (d *Driver) Init(ctx context.Context, api internal.API) (string, internal.RoutePolicy, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client != nil || d.stopDone != nil {
		return "", "", fmt.Errorf("Telegram Driver Already Started")
	}
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	var client *Client
	client = NewClient(d.cfg, func(u *Update) { handleUpdate(serviceCtx, api, client, u) })
	d.api, d.client, d.cancel = api, client, cancel
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		client.Poll(serviceCtx)
	}()
	return "telegram", internal.PolicyMix, nil
}

// Stop 停止轮询并等待后台协程退出。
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
	client.Close()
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
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Send 将事件转发到 telegram 发送路径。
func (d *Driver) Send(ctx context.Context, node *internal.BridgeNode, evt *internal.Event) ([]internal.SendResult, error) {
	d.mu.RLock()
	client, api := d.client, d.api
	d.mu.RUnlock()
	if client == nil {
		return nil, fmt.Errorf("Telegram Driver Not Started")
	}
	return sendEvent(ctx, client, api, node, evt)
}

// GetUserInfo 查询用户的聊天资料。
func (d *Driver) GetUserInfo(ctx context.Context, userID string) (*internal.Sender, error) {
	d.mu.RLock()
	client := d.client
	d.mu.RUnlock()
	if client == nil {
		return nil, fmt.Errorf("Telegram Driver Not Started")
	}
	id, _ := strconv.ParseInt(userID, 10, 64)
	// r 是用于用户资料的 getChat 响应子集。
	var r struct {
		// ID 是聊天 ID。
		ID int64 `json:"id"`
		// FirstName 是名字。
		// LastName 是姓氏。
		// Username 是公开用户名。
		FirstName, LastName, Username string
	}
	if err := client.Call(ctx, "getChat", map[string]any{"chat_id": id}, &r); err != nil {
		return &internal.Sender{ID: userID, Name: userID, Type: internal.SenderUser}, nil
	}
	name := strings.TrimSpace(r.FirstName + " " + r.LastName)
	if name == "" {
		name = r.Username
	}
	if name == "" {
		name = userID
	}
	return &internal.Sender{ID: userID, Name: name, Type: internal.SenderUser}, nil
}

// GetRoomInfo 查询房间的聊天资料。
func (d *Driver) GetRoomInfo(ctx context.Context, roomID string) (*internal.RoomInfo, error) {
	d.mu.RLock()
	client := d.client
	d.mu.RUnlock()
	if client == nil {
		return nil, fmt.Errorf("Telegram Driver Not Started")
	}
	id, err := strconv.ParseInt(roomID, 10, 64)
	if err != nil {
		return &internal.RoomInfo{ID: roomID, Name: roomID}, nil
	}
	// r 是用于聊天资料的 getChat 响应子集。
	var r struct {
		// ID 是聊天 ID。
		ID int64 `json:"id"`
		// Title 是群组或频道标题。
		// Username 是公开用户名。
		// FirstName 是私聊中的名字。
		// LastName 是私聊中的姓氏。
		Title, Username, FirstName, LastName string
	}
	if err = client.Call(ctx, "getChat", map[string]any{"chat_id": id}, &r); err != nil {
		return &internal.RoomInfo{ID: roomID, Name: roomID}, nil
	}
	name := r.Title
	if name == "" {
		name = strings.TrimSpace(r.FirstName + " " + r.LastName)
	}
	if name == "" {
		name = r.Username
	}
	if name == "" {
		name = roomID
	}
	return &internal.RoomInfo{ID: roomID, Name: name}, nil
}

// CreateRoom 返回配置的枢纽聊天或给定房间 ID。
func (d *Driver) CreateRoom(ctx context.Context, info *internal.RoomInfo) (string, error) {
	if d.cfg.HubChat != "" {
		return d.cfg.HubChat, nil
	}
	if info != nil && info.ID != "" {
		return info.ID, nil
	}
	return "", fmt.Errorf("Telegram Hub Chat Not Configured")
}

// unixTime 转换 unix 秒，零值回退为当前时间。
func unixTime(sec int64) time.Time {
	if sec == 0 {
		return time.Now()
	}
	return time.Unix(sec, 0)
}

// telegramMessageKey 格式化聊天消息的事件 ID。
func telegramMessageKey(chatID, messageID int64) string {
	return fmt.Sprintf("%d:%d", chatID, messageID)
}

// telegramMessageKeyForRoom 由房间 ID 和消息 ID 格式化事件 ID。
func telegramMessageKeyForRoom(roomID string, messageID int64) string {
	return fmt.Sprintf("%s:%d", roomID, messageID)
}

// telegramRawMessageID 从事件键中提取数字消息 ID。
func telegramRawMessageID(key string) string {
	if separator := strings.LastIndexByte(key, ':'); separator >= 0 && separator < len(key)-1 {
		return key[separator+1:]
	}
	return key
}

// telegramAPIMessageID 尽可能将 API 消息 ID 渲染为数字。
func telegramAPIMessageID(key string) any {
	raw := telegramRawMessageID(key)
	if value, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return value
	}
	return raw
}
