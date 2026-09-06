package matrix

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"

	"Relify/internal"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/appservice"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// init 注册 matrix 驱动工厂。
func init() {
	internal.RegisterDriver("matrix", NewMatrix)
}

// Matrix 是基于 mautrix appservice 构建的 matrix 平台适配器。
type Matrix struct {
	// cfg 是解析后的驱动配置。
	cfg *Config
	// api 是用于提交事件的核心 API。
	api internal.API
	// as 是与 homeserver 通信的 appservice 客户端。
	as *appservice.AppService
	// botUserID 是 appservice 机器人用户 ID。
	botUserID id.UserID
	// cache 缓存 ghost 资料、成员信息和表情回应负载。
	cache sync.Map
	// initMu 串行化 Init 和 Stop。
	initMu sync.Mutex
	// serveMu 保护服务状态及 ghost 资料协程的记账信息。
	serveMu sync.Mutex
	// server 是事务 HTTP 服务器。
	server *http.Server
	// serveStop 取消服务上下文。
	serveStop context.CancelFunc
	// serveCtx 是绑定到运行中服务器的上下文。
	serveCtx context.Context
	// serveWG 跟踪所有服务协程。
	serveWG sync.WaitGroup
}

// NewMatrix 解析配置并返回一个 matrix 驱动。
func NewMatrix(props internal.Properties) (internal.Driver, error) {
	cfg, err := parseConfig(props)
	if err != nil {
		return nil, err
	}
	return &Matrix{
		cfg: cfg,
	}, nil
}

// Init 启动 appservice 服务器并返回镜像路由策略。
func (m *Matrix) Init(ctx context.Context, api internal.API) (string, internal.RoutePolicy, error) {
	m.initMu.Lock()
	defer m.initMu.Unlock()

	m.serveMu.Lock()
	running := m.serveStop != nil
	m.serveMu.Unlock()
	if running {
		return "", "", fmt.Errorf("Matrix Driver Already Started")
	}
	m.api = api

	slog.Debug("[Matrix]Driver Initializing", "domain", m.cfg.Domain, "server", m.cfg.APIURL)

	if err := m.initClient(); err != nil {
		return "", "", err
	}

	if err := m.startServe(ctx); err != nil {
		return "", "", err
	}

	slog.Info("[Matrix]Driver Initialized", "bot_user_id", m.botUserID)

	return "matrix", internal.PolicyMirror, nil
}

// Stop 停止 HTTP 服务器并等待所有服务协程结束。
func (m *Matrix) Stop(ctx context.Context) error {
	m.initMu.Lock()
	defer m.initMu.Unlock()
	return m.stopServe(ctx)
}

// requireRunning 在驱动未处于服务状态时返回错误。
func (m *Matrix) requireRunning() error {
	m.serveMu.Lock()
	defer m.serveMu.Unlock()
	if m.as == nil || m.serveStop == nil || m.serveCtx == nil || m.serveCtx.Err() != nil {
		return fmt.Errorf("Matrix Driver Not Started")
	}
	return nil
}

// GetUserInfo 为 matrix 用户 ID 返回一个最小化的发送者。
func (m *Matrix) GetUserInfo(ctx context.Context, userID string) (*internal.Sender, error) {
	return &internal.Sender{
		ID:   userID,
		Name: userID,
		Type: internal.SenderUser,
	}, nil
}

// GetRoomInfo 通过机器人 intent 获取房间名称和头像。
func (m *Matrix) GetRoomInfo(ctx context.Context, roomID string) (*internal.RoomInfo, error) {
	if err := m.requireRunning(); err != nil {
		return nil, err
	}
	rid := id.RoomID(roomID)
	info := &internal.RoomInfo{ID: roomID, Name: roomID}

	var nameRes struct{ Name string }
	if err := m.as.BotIntent().StateEvent(ctx, rid, event.StateRoomName, "", &nameRes); err == nil && nameRes.Name != "" {
		info.Name = nameRes.Name
	}

	var avatarRes struct {
		Url string `json:"url"`
	}
	if err := m.as.BotIntent().StateEvent(ctx, rid, event.StateRoomAvatar, "", &avatarRes); err == nil && avatarRes.Url != "" {
		info.Avatar = m.mxcToURL(avatarRes.Url)
	}

	return info, nil
}

// CreateRoom 创建一个可带别名和头像的私密房间。
func (m *Matrix) CreateRoom(ctx context.Context, info *internal.RoomInfo) (string, error) {
	if info == nil {
		return "", fmt.Errorf("Room Info Empty")
	}
	if err := m.requireRunning(); err != nil {
		return "", err
	}

	req := &mautrix.ReqCreateRoom{
		Name:            info.Name,
		Topic:           info.Topic,
		Visibility:      "private",
		CreationContent: map[string]any{"m.federate": true},
	}

	safeName := m.sanitize(info.Name)
	if safeName != "" {
		req.RoomAliasName = fmt.Sprintf("%s%s", m.cfg.AppService.Namespace, safeName)
	}

	if info.Avatar != "" {
		mxc, err := m.uploadFromURL(ctx, m.as.BotIntent(), info.Avatar, "")
		if err == nil && mxc != "" {
			req.InitialState = []*event.Event{{
				Type:     event.StateRoomAvatar,
				StateKey: func(s string) *string { return &s }(""),
				Content: event.Content{
					Parsed: &event.RoomAvatarEventContent{URL: id.ContentURIString(mxc)},
				},
			}}
		}
	}

	resp, err := m.as.BotIntent().CreateRoom(ctx, req)
	if err != nil {
		if req.RoomAliasName != "" {
			req.RoomAliasName = ""
			resp, err = m.as.BotIntent().CreateRoom(ctx, req)
		}
		if err != nil {
			return "", err
		}
	}

	if m.cfg.AutoInvite != "" {
		m.as.BotIntent().InviteUser(ctx, resp.RoomID, &mautrix.ReqInviteUser{
			UserID: id.UserID(m.cfg.AutoInvite),
		})
	}

	return resp.RoomID.String(), nil
}
