package matrix

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"Relify/internal"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/appservice"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// AppServiceConfig 是 matrix 配置中 appservice 注册信息的子集。
type AppServiceConfig struct {
	// ID 是 appservice 注册 ID。
	ID string `json:"id" yaml:"id"`
	// Token 是与 homeserver 共享的 appservice 令牌。
	Token string `json:"token" yaml:"token"`
	// Namespace 是 ghost 用户和房间别名的前缀。
	Namespace string `json:"namespace" yaml:"namespace"`
	// Listen 是 homeserver 推送事务的公开 URL。
	Listen string `json:"listen" yaml:"listen"`
}

// Config 是 matrix 驱动的配置。
type Config struct {
	// APIURL 是用于客户端 API 调用的 homeserver 基础 URL。
	APIURL string `json:"api_url" yaml:"api_url"`
	// Domain 是 matrix 用户和房间 ID 中的 homeserver 域名部分。
	Domain string `json:"domain" yaml:"domain"`
	// ServerDomain 覆盖用于构建媒体下载 URL 的公开域名。
	ServerDomain string `json:"server_domain" yaml:"server_domain"`
	// AppService 是 appservice 注册配置。
	AppService AppServiceConfig `json:"appservice" yaml:"appservice"`
	// AutoInvite 是被邀请加入每个新建房间的可选用户。
	AutoInvite string `json:"auto_invite" yaml:"auto_invite"`
}

// parseConfig 将属性解码为经过校验的 matrix 配置。
func parseConfig(p internal.Properties) (*Config, error) {
	b, _ := json.Marshal(p)
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	if c.AppService.Namespace == "" {
		c.AppService.Namespace = "relify_"
	}
	if c.ServerDomain == "" {
		c.ServerDomain = c.Domain
	}
	if c.APIURL == "" || c.Domain == "" {
		return nil, fmt.Errorf("Matrix API URL And Domain Required")
	}
	if c.AppService.ID == "" || c.AppService.Token == "" || c.AppService.Listen == "" {
		return nil, fmt.Errorf("Matrix AppService ID, Token And Listen Required")
	}
	return &c, nil
}

// initClient 构建 appservice 实例、注册信息和状态存储。
func (m *Matrix) initClient() error {
	as := appservice.Create()
	as.HomeserverDomain = m.cfg.Domain
	as.Registration = &appservice.Registration{
		ID:              m.cfg.AppService.ID,
		URL:             m.cfg.AppService.Listen,
		AppToken:        m.cfg.AppService.Token,
		ServerToken:     m.cfg.AppService.Token,
		SenderLocalpart: "relify",
		Namespaces: appservice.Namespaces{
			UserIDs:     appservice.NamespaceList{{Exclusive: true, Regex: fmt.Sprintf("@%s.*", m.cfg.AppService.Namespace)}},
			RoomAliases: appservice.NamespaceList{{Exclusive: true, Regex: fmt.Sprintf("#%s.*:%s", m.cfg.AppService.Namespace, m.cfg.Domain)}},
		},
	}

	if err := as.SetHomeserverURL(m.cfg.APIURL); err != nil {
		return err
	}

	as.StateStore = &AppServiceStateStore{
		StateStore:    mautrix.NewMemoryStateStore(),
		registrations: sync.Map{},
	}

	m.as = as
	m.botUserID = id.NewUserID("relify", m.cfg.Domain)
	return nil
}

// startServe 启动事务 HTTP 服务器和事件泵协程。
func (m *Matrix) startServe(ctx context.Context) error {
	addr := extractPort(m.cfg.AppService.Listen)
	m.serveMu.Lock()
	defer m.serveMu.Unlock()
	if m.serveStop != nil {
		return fmt.Errorf("Matrix HTTP Server Already Started")
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("Matrix HTTP Listen Failed: %w", err)
	}

	serveCtx, cancel := context.WithCancel(ctx)
	server := &http.Server{Addr: listener.Addr().String(), Handler: m.as.Router}
	m.as.Events = make(chan *event.Event, 100)
	m.server = server
	m.serveStop = cancel
	m.serveCtx = serveCtx

	m.serveWG.Add(1)
	go func() {
		defer m.serveWG.Done()
		for {
			select {
			case evt, ok := <-m.as.Events:
				if !ok {
					return
				}
				if evt != nil {
					m.processEventContext(serveCtx, evt)
				}
			case <-serveCtx.Done():
				return
			}
		}
	}()

	m.serveWG.Add(1)
	go func() {
		defer m.serveWG.Done()
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			slog.Error("[Matrix]HTTP Server Error", "error", err)
		}
		cancel()
	}()

	m.serveWG.Add(1)
	go func() {
		defer m.serveWG.Done()
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
			if err := m.as.BotIntent().EnsureRegistered(serveCtx); err != nil && serveCtx.Err() == nil {
				slog.Warn("[Matrix]Bot Register Failed", "error", err)
			}
		case <-serveCtx.Done():
		}
	}()

	m.serveWG.Add(1)
	go func() {
		defer m.serveWG.Done()
		<-serveCtx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
		}
	}()

	return nil
}

// stopServe 关闭 HTTP 服务器并等待服务协程退出。
func (m *Matrix) stopServe(ctx context.Context) error {
	m.serveMu.Lock()
	server := m.server
	cancel := m.serveStop
	m.serveMu.Unlock()
	if cancel == nil {
		return nil
	}

	cancel()
	err := server.Shutdown(ctx)
	if err != nil {
		_ = server.Close()
	}

	done := make(chan struct{})
	go func() {
		m.serveWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		m.serveMu.Lock()
		if m.server == server {
			m.server = nil
			m.serveStop = nil
			m.serveCtx = nil
		}
		m.serveMu.Unlock()
		return err
	case <-ctx.Done():
		if err != nil {
			return err
		}
		return ctx.Err()
	}
}

// sanitize 将字符串映射为安全的 localpart 或别名片段。
func (m *Matrix) sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '.' || r == '_' {
			return r
		}
		return '_'
	}, strings.ToLower(s))
}

// extractPort 将监听 URL 缩减为主机和端口部分。
func extractPort(addr string) string {
	u, err := url.Parse(addr)
	if err == nil && u.Host != "" {
		return u.Host
	}
	return addr
}

// AppServiceStateStore 是跟踪注册信息和权力等级的最小状态存储。
type AppServiceStateStore struct {
	// StateStore 是嵌入的 mautrix 内存状态存储。
	mautrix.StateStore
	// registrations 记录哪些用户已知已注册。
	registrations sync.Map
}

// IsRegistered 报告该用户是否已注册。
func (s *AppServiceStateStore) IsRegistered(ctx context.Context, userID id.UserID) (bool, error) {
	val, ok := s.registrations.Load(userID)
	return ok && val.(bool), nil
}

// MarkRegistered 将用户记录为已注册。
func (s *AppServiceStateStore) MarkRegistered(ctx context.Context, userID id.UserID) error {
	s.registrations.Store(userID, true)
	return nil
}

// GetPowerLevel 返回用户权力等级，默认为零。
func (s *AppServiceStateStore) GetPowerLevel(ctx context.Context, roomID id.RoomID, userID id.UserID) (int, error) {
	levels, err := s.StateStore.GetPowerLevels(ctx, roomID)
	if err != nil {
		return 0, err
	}
	if levels == nil {
		return 0, nil
	}
	return levels.GetUserLevel(userID), nil
}

// GetPowerLevelRequirement 返回发送某事件类型所需的权力等级。
func (s *AppServiceStateStore) GetPowerLevelRequirement(ctx context.Context, roomID id.RoomID, eventType event.Type) (int, error) {
	levels, err := s.StateStore.GetPowerLevels(ctx, roomID)
	if err != nil {
		return 0, err
	}
	if levels == nil {
		levels = &event.PowerLevelsEventContent{}
	}
	return levels.GetEventLevel(eventType), nil
}

// HasPowerLevel 报告用户是否可以在房间中发送某事件类型。
func (s *AppServiceStateStore) HasPowerLevel(ctx context.Context, roomID id.RoomID, userID id.UserID, eventType event.Type) (bool, error) {
	level, err := s.GetPowerLevel(ctx, roomID, userID)
	if err != nil {
		return false, err
	}
	required, err := s.GetPowerLevelRequirement(ctx, roomID, eventType)
	if err != nil {
		return false, err
	}
	return level >= required, nil
}
