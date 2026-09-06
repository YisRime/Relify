package milky

import (
	"bufio"
	"bytes"
	"context"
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
	"time"

	"github.com/gorilla/websocket"
)

const (
	// transportWebSocket 选择 WebSocket 事件传输方式。
	transportWebSocket = "websocket"
	// transportSSE 选择服务器推送事件（SSE）传输方式。
	transportSSE = "sse"
	// transportWebhook 选择 Webhook 事件传输方式。
	transportWebhook = "webhook"
)

// Config 是 milky 驱动配置。
type Config struct {
	// APIURL 是 HTTP 基础 URL，接受 ws 协议。
	APIURL string `json:"api_url" yaml:"api_url"`
	// AccessToken 用于授权 API 调用和事件连接。
	AccessToken string `json:"access_token" yaml:"access_token"`
	// EventTransport 选择事件传输方式：websocket、sse 或 webhook。
	EventTransport string `json:"event_transport" yaml:"event_transport"`
	// Listen 是 webhook 监听地址。
	Listen string `json:"listen" yaml:"listen"`
	// HubChat 是混合模式的中心房间 ID。
	HubChat string `json:"hub_chat" yaml:"hub_chat"`
}

// normalize 将传输方式设置转为小写。
func (c *Config) normalize() {
	c.APIURL = strings.TrimRight(strings.TrimSpace(c.APIURL), "/")
	c.EventTransport = strings.ToLower(strings.TrimSpace(c.EventTransport))
	if c.EventTransport == "" {
		c.EventTransport = transportWebSocket
	}
}

// Client 负责 milky HTTP API 访问和事件传输。
type Client struct {
	// conf 是规范化后的驱动配置。
	conf *Config
	// onEvent 接收原始事件负载。
	onEvent func([]byte)
	// http 是 API HTTP 客户端。
	http *http.Client
	// events 是用于长连接事件流的 HTTP 客户端。
	events *http.Client
	// mu 保护启动状态。
	mu sync.Mutex
	// started 记录是否有传输正在运行。
	started bool
	// ctx 是客户端生命周期上下文。
	ctx context.Context
	// cancel 取消客户端生命周期上下文。
	cancel context.CancelFunc
	// server 是 webhook HTTP 服务器。
	server *http.Server
	// wg 跟踪传输协程。
	wg sync.WaitGroup
	// sent 记录已上传的文件 ID，用于抑制回显事件。
	sent sync.Map
}

// NewClient 使用规范化后的配置构建客户端。
func NewClient(conf *Config, onEvent func([]byte)) *Client {
	conf.normalize()
	return &Client{
		conf:    conf,
		onEvent: onEvent,
		http:    &http.Client{Timeout: 30 * time.Second},
		events:  &http.Client{},
	}
}

// Start 启动配置的事件传输方式。
func (c *Client) Start(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.started {
		return errors.New("Milky Client Already Started")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.conf.APIURL == "" {
		return errors.New("Milky API URL Required")
	}
	c.ctx, c.cancel = context.WithCancel(ctx)
	switch c.conf.EventTransport {
	case transportWebSocket:
		if _, err := c.eventURL("ws"); err != nil {
			c.cancel()
			return err
		}
		c.wg.Add(1)
		go c.webSocketLoop()
	case transportSSE:
		if _, err := c.eventURL("http"); err != nil {
			c.cancel()
			return err
		}
		c.wg.Add(1)
		go c.sseLoop()
	case transportWebhook:
		if c.conf.Listen == "" {
			c.cancel()
			return errors.New("Milky Webhook Listen Required")
		}
		listener, err := net.Listen("tcp", c.conf.Listen)
		if err != nil {
			c.cancel()
			return fmt.Errorf("Milky Webhook Listening Failed: %w", err)
		}
		c.server = &http.Server{Addr: listener.Addr().String(), Handler: c.webhookHandler()}
		c.wg.Add(1)
		go c.serveWebhook(listener)
	default:
		c.cancel()
		return fmt.Errorf("Milky Event Transport Unsupported: %s", c.conf.EventTransport)
	}
	c.started = true
	return nil
}

// Close 停止传输并等待其协程退出。
func (c *Client) Close(ctx context.Context) error {
	c.mu.Lock()
	if !c.started {
		c.mu.Unlock()
		return nil
	}
	c.started = false
	cancel, server := c.cancel, c.server
	c.server = nil
	c.mu.Unlock()
	cancel()
	c.http.CloseIdleConnections()
	c.events.CloseIdleConnections()
	if server != nil {
		if err := server.Shutdown(ctx); err != nil {
			_ = server.Close()
		}
	}
	done := make(chan struct{})
	go func() {
		c.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Call 请求一个 API 端点并解包响应信封。
func (c *Client) Call(ctx context.Context, endpoint string, params any, result any) error {
	if params == nil {
		params = map[string]any{}
	}
	body, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("Milky Request Marshaling Failed: %w", err)
	}
	apiURL, err := c.apiURL(endpoint)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	c.authorize(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("Milky API Request Failed: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("Milky API Response Reading Failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Milky HTTP Status Error: %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var envelope struct {
		Status  string          `json:"status"`
		RetCode int             `json:"retcode"`
		Data    json.RawMessage `json:"data"`
		Message string          `json:"message"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return fmt.Errorf("Milky API Response Parsing Failed: %w", err)
	}
	if envelope.Status != "ok" || envelope.RetCode != 0 {
		return fmt.Errorf("Milky API Call Failed (%d): %s", envelope.RetCode, envelope.Message)
	}
	if result == nil || len(envelope.Data) == 0 || bytes.Equal(envelope.Data, []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(envelope.Data, result); err != nil {
		return fmt.Errorf("Milky API Data Parsing Failed: %w", err)
	}
	return nil
}

// apiURL 构造 API 端点 URL，规范化 ws 协议。
func (c *Client) apiURL(endpoint string) (string, error) {
	base, err := url.Parse(c.conf.APIURL)
	if err != nil {
		return "", fmt.Errorf("Milky API URL Invalid: %w", err)
	}
	switch base.Scheme {
	case "http", "https":
	case "ws":
		base.Scheme = "http"
	case "wss":
		base.Scheme = "https"
	default:
		return "", fmt.Errorf("Milky API URL Scheme Unsupported: %s", c.conf.APIURL)
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/api/" + strings.TrimLeft(endpoint, "/")
	return base.String(), nil
}

// eventURL 按传输方式构造事件端点 URL。
func (c *Client) eventURL(kind string) (string, error) {
	base, err := url.Parse(c.conf.APIURL)
	if err != nil {
		return "", fmt.Errorf("Milky API URL Invalid: %w", err)
	}
	if kind == "ws" {
		switch base.Scheme {
		case "http":
			base.Scheme = "ws"
		case "https":
			base.Scheme = "wss"
		case "ws", "wss":
		default:
			return "", fmt.Errorf("Milky Websocket Establishing Failed: %s", c.conf.APIURL)
		}
	} else {
		switch base.Scheme {
		case "ws":
			base.Scheme = "http"
		case "wss":
			base.Scheme = "https"
		case "http", "https":
		default:
			return "", fmt.Errorf("Milky SSE Establishing Failed: %s", c.conf.APIURL)
		}
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/event"
	return base.String(), nil
}

// authorize 在配置了令牌时设置 Bearer 认证头。
func (c *Client) authorize(req *http.Request) {
	if c.conf.AccessToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.conf.AccessToken)
	}
}

// webSocketLoop 保持 WebSocket 事件流连接并自动重试。
func (c *Client) webSocketLoop() {
	defer c.wg.Done()
	eventURL, _ := c.eventURL("ws")
	for c.ctx.Err() == nil {
		header := http.Header{}
		if c.conf.AccessToken != "" {
			header.Set("Authorization", "Bearer "+c.conf.AccessToken)
		}
		conn, _, err := websocket.DefaultDialer.DialContext(c.ctx, eventURL, header)
		if err != nil {
			slog.Warn("[Milky]Websocket Connect Failed", "err", err)
			if !waitRetry(c.ctx) {
				return
			}
			continue
		}
		slog.Info("[Milky]Websocket Connected", "address", eventURL)
		connectionDone := make(chan struct{})
		go func() {
			select {
			case <-c.ctx.Done():
				_ = conn.Close()
			case <-connectionDone:
			}
		}()
		for c.ctx.Err() == nil {
			_, data, readErr := conn.ReadMessage()
			if readErr != nil {
				break
			}
			c.dispatchEvent(data)
		}
		_ = conn.Close()
		close(connectionDone)
		if !waitRetry(c.ctx) {
			return
		}
	}
}

// sseLoop 保持 SSE 事件流连接并自动重试。
func (c *Client) sseLoop() {
	defer c.wg.Done()
	eventURL, _ := c.eventURL("http")
	for c.ctx.Err() == nil {
		req, err := http.NewRequestWithContext(c.ctx, http.MethodGet, eventURL, nil)
		if err == nil {
			req.Header.Set("Accept", "text/event-stream")
			c.authorize(req)
			var resp *http.Response
			resp, err = c.events.Do(req)
			if err == nil {
				if resp.StatusCode == http.StatusOK {
					c.readSSE(resp.Body)
				} else {
					err = fmt.Errorf("HTTP %d", resp.StatusCode)
				}
				_ = resp.Body.Close()
			}
		}
		if c.ctx.Err() != nil {
			return
		}
		slog.Warn("[Milky]SSE Connection Lost", "err", err)
		if !waitRetry(c.ctx) {
			return
		}
	}
}

// readSSE 读取 SSE 流并分发数据帧。
func (c *Client) readSSE(reader io.Reader) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	var data strings.Builder
	flush := func() {
		if data.Len() == 0 {
			return
		}
		payload := strings.TrimSuffix(data.String(), "\n")
		data.Reset()
		c.dispatchEvent([]byte(payload))
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, "data:") {
			value := strings.TrimPrefix(line, "data:")
			value = strings.TrimPrefix(value, " ")
			data.WriteString(value)
			data.WriteByte('\n')
		}
	}
	flush()
}

// webhookHandler 构造校验并分发事件的 webhook 端点。
func (c *Client) webhookHandler() http.Handler {
	mux := http.NewServeMux()
	handler := func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if c.conf.AccessToken != "" && req.Header.Get("Authorization") != "Bearer "+c.conf.AccessToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 16<<20))
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		c.dispatchEvent(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}
	mux.HandleFunc("/event", handler)
	mux.HandleFunc("/", handler)
	return mux
}

// serveWebhook 持续提供 webhook 监听直至关闭。
func (c *Client) serveWebhook(listener net.Listener) {
	defer c.wg.Done()
	if err := c.server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("[Milky]Webhook Server Exited", "err", err)
	}
}

// dispatchEvent 将有效的 JSON 负载转发给事件回调。
func (c *Client) dispatchEvent(data []byte) {
	if c.onEvent != nil && json.Valid(data) {
		c.onEvent(data)
	}
}

// markSentFile 记录本机器人上传的文件 ID。
func (c *Client) markSentFile(fileID string) {
	if fileID != "" {
		c.sent.Store(fileID, time.Now())
	}
}

// consumeSentFile 报告并清除最近上传的文件 ID。
func (c *Client) consumeSentFile(fileID string) bool {
	value, ok := c.sent.LoadAndDelete(fileID)
	if !ok {
		return false
	}
	return time.Since(value.(time.Time)) <= 5*time.Minute
}

// waitRetry 等待重试间隔，上下文结束时返回 false。
func waitRetry(ctx context.Context) bool {
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
