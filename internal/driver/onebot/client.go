package onebot

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// Config 是 OneBot 驱动配置。
type Config struct {
	// Address 是端点：正向模式为 ws 或 wss，HTTP 模式为 http，否则为反向 WS 监听地址。
	Address string `json:"address" yaml:"address"`
	// AccessToken 授权正向 WS 拨号、HTTP 调用与反向 WS 握手。
	AccessToken string `json:"access_token" yaml:"access_token"`
	// HubChat 是混列模式的 hub 房间 ID。
	HubChat string `json:"hub_chat" yaml:"hub_chat"`
	// Listen 是 HTTP 模式使用的事件上报监听地址。
	Listen string `json:"listen" yaml:"listen"`
}

// Client 持有 OneBot 连接、待完成的 API 调用与事件回调。
type Client struct {
	// conf 是驱动配置。
	conf *Config
	// onEv 是以每个事件载荷调用的回调。
	onEv func([]byte)
	// conn 是活跃的 WebSocket 连接。
	conn *websocket.Conn
	// mu 保护 conn。
	mu sync.RWMutex
	// writeMu 串行化 WebSocket 写入。
	writeMu sync.Mutex
	// http 是 HTTP 模式与事件上报使用的 HTTP 客户端。
	http *http.Client
	// pending 将请求 echo 映射到响应通道。
	pending sync.Map
	// seq 是生成请求 echo 的原子计数器。
	seq int64
	// closeCh 在客户端开始关闭时关闭。
	closeCh chan struct{}
	// once 确保关闭仅执行一次。
	once sync.Once
	// startMu 串行化 Connect 与 Close。
	startMu sync.Mutex
	// started 记录 Connect 是否已成功。
	started bool
	// ctx 是客户端生命周期上下文。
	ctx context.Context
	// cancel 取消客户端生命周期上下文。
	cancel context.CancelFunc
}

// NewClient 以配置和事件回调构建客户端。
func NewClient(c *Config, handler func([]byte)) *Client {
	ctx, cancel := context.WithCancel(context.Background())
	return &Client{
		conf:    c,
		onEv:    handler,
		closeCh: make(chan struct{}),
		http:    &http.Client{Timeout: 30 * time.Second},
		ctx:     ctx,
		cancel:  cancel,
	}
}

// Connect 启动正向 WS、反向 WS 或 HTTP 模式，并同步报告绑定错误。
func (c *Client) Connect(ctx context.Context) error {
	c.startMu.Lock()
	defer c.startMu.Unlock()
	select {
	case <-c.closeCh:
		return errors.New("OneBot Client Closed")
	default:
	}
	if c.started {
		return errors.New("OneBot Client Already Started")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.HasPrefix(c.conf.Address, "http://") || strings.HasPrefix(c.conf.Address, "https://") {
		if listen := c.conf.Listen; listen != "" {
			listener, err := net.Listen("tcp", listen)
			if err != nil {
				return fmt.Errorf("OneBot HTTP Listening Failed: %w", err)
			}
			go c.serveHTTPEvents(ctx, listener)
		}
		c.started = true
		return nil
	}
	isClient := strings.HasPrefix(c.conf.Address, "ws://") || strings.HasPrefix(c.conf.Address, "wss://")
	if isClient {
		c.started = true
		go c.dialLoop(ctx)
		return nil
	}
	listener, err := net.Listen("tcp", c.conf.Address)
	if err != nil {
		return fmt.Errorf("OneBot Websocket Listening Failed: %w", err)
	}
	c.started = true
	go c.serveLoop(ctx, listener)
	return nil
}

// serveHTTPEvents 提供 HTTP 模式使用的事件上报端点。
func (c *Client) serveHTTPEvents(ctx context.Context, listener net.Listener) {
	server := &http.Server{Addr: listener.Addr().String(), Handler: c.httpEventHandler()}
	go func() {
		select {
		case <-ctx.Done():
		case <-c.closeCh:
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
		}
	}()
	if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
		slog.Error("[OneBot]HTTP Event Server Exited", "err", err)
	}
}

// httpEventHandler 构建校验并分发上报事件的 HTTP 处理器。
func (c *Client) httpEventHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<20)
		data, err := io.ReadAll(r.Body)
		if err != nil {
			var maxBytesError *http.MaxBytesError
			if errors.As(err, &maxBytesError) {
				http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			} else {
				http.Error(w, "bad request", http.StatusBadRequest)
			}
			return
		}
		if c.conf.AccessToken != "" && !c.authorizedEventRequest(r, data) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if c.onEv != nil {
			go c.onEv(data)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","retcode":0,"data":null,"message":"OK","wording":"OK","echo":null}`))
	})
	return mux
}

// authorizedEventRequest 校验 Bearer token、查询参数 token 或 HMAC 签名。
func (c *Client) authorizedEventRequest(r *http.Request, body []byte) bool {
	if r.Header.Get("Authorization") == "Bearer "+c.conf.AccessToken || r.URL.Query().Get("access_token") == c.conf.AccessToken {
		return true
	}
	signature := strings.TrimPrefix(r.Header.Get("X-Signature"), "sha1=")
	if signature == "" {
		return false
	}
	mac := hmac.New(sha1.New, []byte(c.conf.AccessToken))
	_, _ = mac.Write(body)
	expected := fmt.Sprintf("%x", mac.Sum(nil))
	return hmac.Equal([]byte(signature), []byte(expected))
}

// Close 取消客户端上下文并关闭活跃连接。
func (c *Client) Close() {
	c.once.Do(func() {
		c.startMu.Lock()
		defer c.startMu.Unlock()
		c.cancel()
		close(c.closeCh)
		c.http.CloseIdleConnections()
		c.disconnect()
	})
}

// Call 调用一个动作并等待匹配的 echo 响应。
func (c *Client) Call(ctx context.Context, action string, params any) ([]byte, error) {
	select {
	case <-c.closeCh:
		return nil, errors.New("OneBot Client Closed")
	default:
	}
	callCtx, cancel := context.WithCancel(ctx)
	stopCancel := context.AfterFunc(c.ctx, cancel)
	defer stopCancel()
	defer cancel()
	ctx = callCtx
	if strings.HasPrefix(c.conf.Address, "http://") || strings.HasPrefix(c.conf.Address, "https://") {
		return c.callHTTP(ctx, action, params)
	}
	c.mu.RLock()
	conn := c.conn
	c.mu.RUnlock()

	if conn == nil {
		return nil, errors.New("Websocket Not Connected")
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	echo := fmt.Sprintf("%d", atomic.AddInt64(&c.seq, 1))
	respCh := make(chan []byte, 1)
	c.pending.Store(echo, respCh)
	defer c.pending.Delete(echo)

	payload := map[string]any{
		"action": action,
		"params": params,
		"echo":   echo,
	}

	c.writeMu.Lock()
	err := conn.WriteJSON(payload)
	c.writeMu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("Message Writing Failed: %w", err)
	}
	select {
	case data := <-respCh:
		return data, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// callHTTP 通过 HTTP 端点调用一个动作。
func (c *Client) callHTTP(ctx context.Context, action string, params any) ([]byte, error) {
	body, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	endpoint, err := url.JoinPath(c.conf.Address, action)
	if err != nil {
		return nil, fmt.Errorf("OneBot Endpoint Parsing Failed: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.conf.AccessToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.conf.AccessToken)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("OneBot API Request Failed (HTTP %d): %s", resp.StatusCode, string(data))
	}
	var status struct {
		Status  string `json:"status"`
		RetCode int    `json:"retcode"`
		Msg     string `json:"msg"`
		Message string `json:"message"`
		Wording string `json:"wording"`
	}
	if json.Unmarshal(data, &status) == nil && (status.Status == "failed" || status.RetCode != 0) {
		message := firstConfigured(status.Msg, status.Message, status.Wording, "unknown error")
		return nil, fmt.Errorf("OneBot API Request Failed (%d): %s", status.RetCode, message)
	}
	return data, nil
}

// dialLoop 通过重试保持正向 WebSocket 连接存活。
func (c *Client) dialLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	headers := http.Header{}
	if c.conf.AccessToken != "" {
		headers.Set("Authorization", "Bearer "+c.conf.AccessToken)
	}
	for {
		connectionDone := make(chan struct{})
		dialer := *websocket.DefaultDialer
		netDialer := &net.Dialer{}
		dialer.NetDialContext = func(dialCtx context.Context, network, address string) (net.Conn, error) {
			rawConn, err := netDialer.DialContext(dialCtx, network, address)
			if err != nil {
				return nil, err
			}
			go func() {
				select {
				case <-ctx.Done():
					_ = rawConn.Close()
				case <-c.closeCh:
					_ = rawConn.Close()
				case <-connectionDone:
				}
			}()
			return rawConn, nil
		}
		conn, _, err := dialer.DialContext(ctx, c.conf.Address, headers)
		if err != nil {
			close(connectionDone)
			select {
			case <-ctx.Done():
				return
			case <-c.closeCh:
				return
			default:
			}
			slog.Warn("[OneBot]Websocket Connect Failed", "err", err)
			select {
			case <-ticker.C:
				continue
			case <-ctx.Done():
			case <-c.closeCh:
			}
			return
		}
		select {
		case <-ctx.Done():
			_ = conn.Close()
			close(connectionDone)
			return
		case <-c.closeCh:
			_ = conn.Close()
			close(connectionDone)
			return
		default:
		}

		slog.Info("[OneBot]Forward Websocket Connected", "addr", c.conf.Address)
		c.handleConnection(ctx, conn)
		close(connectionDone)

		select {
		case <-ctx.Done():
			return
		case <-c.closeCh:
			return
		default:
			slog.Info("[OneBot]Websocket Reconnecting")
		}
	}
}

// serveLoop 接受反向 WebSocket 连接，直到关闭。
func (c *Client) serveLoop(ctx context.Context, listener net.Listener) {
	upgrader := websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool { return true },
	}
	server := &http.Server{
		Addr: listener.Addr().String(),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.conf.AccessToken != "" {
				token := r.URL.Query().Get("access_token")
				auth := r.Header.Get("Authorization")
				if token != c.conf.AccessToken && auth != "Bearer "+c.conf.AccessToken {
					w.WriteHeader(http.StatusForbidden)
					return
				}
			}
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			slog.Info("[OneBot]Reverse Websocket Connected", "remote", r.RemoteAddr)
			c.handleConnection(ctx, conn)
		}),
	}
	go func() {
		select {
		case <-ctx.Done():
		case <-c.closeCh:
		}
		c.disconnect()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
		}
	}()
	if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
		slog.Error("[OneBot]Websocket Listener Exited", "err", err)
	}
}

// handleConnection 读取帧并分发响应与事件。
func (c *Client) handleConnection(ctx context.Context, conn *websocket.Conn) {
	connectionDone := make(chan struct{})
	defer close(connectionDone)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-c.closeCh:
			_ = conn.Close()
		case <-connectionDone:
		}
	}()
	c.mu.Lock()
	if c.conn != nil {
		_ = c.conn.Close()
	}
	c.conn = conn
	c.mu.Unlock()
	defer c.disconnectConnection(conn)

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			if !websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
				slog.Warn("[OneBot]Message Read Failed", "err", err)
			}
			return
		}
		var base struct {
			Echo string `json:"echo"`
		}
		if json.Unmarshal(data, &base) == nil && base.Echo != "" {
			if ch, ok := c.pending.Load(base.Echo); ok {
				select {
				case ch.(chan []byte) <- data:
				default:
				}
				continue
			}
		}
		if c.onEv != nil {
			go c.onEv(data)
		}
	}
}

// disconnect 关闭活跃连接。
func (c *Client) disconnect() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
}

// disconnectConnection 仅在连接仍是活跃连接时关闭它。
func (c *Client) disconnectConnection(conn *websocket.Conn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == conn {
		_ = c.conn.Close()
		c.conn = nil
	}
}

// firstConfigured 返回第一个非空字符串，否则返回空字符串。
func firstConfigured(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
