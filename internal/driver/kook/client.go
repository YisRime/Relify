package kook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// Config 是 kook 驱动配置。
type Config struct {
	// Token 是用于 REST 和网关认证的机器人令牌。
	Token string `json:"token" yaml:"token"`
	// APIURL 是 REST 基础地址。
	APIURL string `json:"api_url" yaml:"api_url"`
	// HubChat 是混合模式中心频道 ID。
	HubChat string `json:"hub_chat" yaml:"hub_chat"`
	// IgnoreBots 丢弃其他机器人发送的消息。
	IgnoreBots bool `json:"ignore_bots" yaml:"ignore_bots"`
	// MaxUploadMB 限制为转传而下载的媒体大小。
	MaxUploadMB int `json:"max_upload_mb" yaml:"max_upload_mb"`
}

// normalize 裁剪 API 地址并应用上传默认值。
func (c *Config) normalize() {
	c.APIURL = strings.TrimRight(strings.TrimSpace(c.APIURL), "/")
	if c.APIURL == "" {
		c.APIURL = "https://www.kookapp.cn/api/v3"
	}
	if c.MaxUploadMB <= 0 {
		c.MaxUploadMB = 24
	}
}

// maxUpload 将 MB 上限转换为字节数。
func (c *Config) maxUpload() int64 { return int64(c.MaxUploadMB) << 20 }

// gatewaySignal 是网关信号的通用信封。
type gatewaySignal struct {
	// S 是信号类型编号。
	S int `json:"s"`
	// D 是信号负载。
	D json.RawMessage `json:"d"`
	// SN 是事件的有序序号。
	SN int `json:"sn"`
}

// envelope 是统一的 REST 响应包装。
type envelope struct {
	// Code 在成功时为零。
	Code int `json:"code"`
	// Message 是失败时的错误信息。
	Message string `json:"message"`
	// Data 是响应负载。
	Data json.RawMessage `json:"data"`
}

// Client 封装 kook REST API 和 WebSocket 网关生命周期。
type Client struct {
	// cfg 是规范化后的驱动配置。
	cfg *Config
	// onEvent 按 sn 顺序接收网关事件负载。
	onEvent func(json.RawMessage)
	// http 是 REST HTTP 客户端。
	http *http.Client
	// wsDial 是网关的 WebSocket 拨号器。
	wsDial *websocket.Dialer

	// ctx 是客户端生命周期上下文。
	ctx context.Context
	// cancel 取消客户端生命周期上下文。
	cancel context.CancelFunc
	// wg 跟踪网关协程。
	wg sync.WaitGroup
	// once 保证一次性取消。
	once sync.Once

	// mu 保护会话状态与缓冲。
	mu sync.Mutex
	// botID 是机器人用户 ID。
	botID string
	// sessionID 是当前网关会话 ID。
	sessionID string
	// lastSN 是最后分发的序号。
	lastSN int
	// resumable 表示是否可以恢复会话。
	resumable bool
	// authFailed 记录认证失败的握手。
	authFailed bool
	// buffer 暂存乱序到达等待补齐的事件。
	buffer map[int]json.RawMessage
	// next 保存可按序分发的事件。
	next []json.RawMessage
	// lastPong 是上次收到 pong 的时间。
	lastPong time.Time

	// gatewayStarted 标记网关循环正在运行。
	gatewayStarted bool
	// gatewayCtx 是运行中网关的上下文。
	gatewayCtx context.Context

	// sent 记录本机器人近期操作过的消息 ID 以抑制回声。
	sent sync.Map

	// directRooms 记录属于私聊的房间。
	directRooms sync.Map
}

// NewClient 用规范化配置和后台上下文构建客户端。
func NewClient(cfg *Config, onEvent func(json.RawMessage)) *Client {
	cfg.normalize()
	ctx, cancel := context.WithCancel(context.Background())
	return &Client{
		cfg:     cfg,
		onEvent: onEvent,
		http:    &http.Client{Timeout: 60 * time.Second},
		wsDial:  &websocket.Dialer{HandshakeTimeout: 15 * time.Second},
		ctx:     ctx,
		cancel:  cancel,
	}
}

// Close 取消客户端并等待网关协程结束。
func (c *Client) Close(ctx context.Context) error {
	c.cancel()
	c.http.CloseIdleConnections()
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

// BotID 返回已知的机器人用户 ID，可能为空。
func (c *Client) BotID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.botID
}

// markSent 记录本机器人操作过的消息 ID。
func (c *Client) markSent(msgID string) {
	if msgID != "" {
		c.sent.Store(msgID, time.Now())
	}
}

// isSent 报告本机器人近期是否操作过该消息。
func (c *Client) isSent(msgID string) bool {
	if msgID == "" {
		return false
	}
	value, ok := c.sent.Load(msgID)
	if !ok {
		return false
	}
	if time.Since(value.(time.Time)) > 5*time.Minute {
		c.sent.Delete(msgID)
		return false
	}
	return true
}

// rememberDirect 将房间标记为私聊。
func (c *Client) rememberDirect(roomID string) {
	if roomID != "" {
		c.directRooms.Store(roomID, true)
	}
}

// isDirect 报告房间是否为私聊。
func (c *Client) isDirect(roomID string) bool {
	_, ok := c.directRooms.Load(roomID)
	return ok
}

// Call 调用 REST 接口，将 GET 参数编码进查询串。
func (c *Client) Call(ctx context.Context, method, endpoint string, params any, out any) error {
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	endpoint = strings.TrimLeft(endpoint, "/")
	var body io.Reader
	switch method {
	case http.MethodGet:
		if query := encodeQuery(params); query != "" {
			endpoint += "?" + query
		}
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		buf, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("Kook Request Marshaling Failed: %w", err)
		}
		body = bytes.NewReader(buf)
	default:
		return fmt.Errorf("Unsupported Kook Method: %s", method)
	}
	req, err := http.NewRequestWithContext(callCtx, method, c.cfg.APIURL+"/"+endpoint, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bot "+c.cfg.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("Kook API Requesting Failed: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("Kook API Response Reading Failed: %w", err)
	}
	var result envelope
	if err = json.Unmarshal(data, &result); err != nil {
		return fmt.Errorf("Kook API Response Parsing Failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if result.Code != 0 {
		return fmt.Errorf("Kook %s Request Failed (%d): %s", endpoint, result.Code, result.Message)
	}
	if out == nil || len(result.Data) == 0 || bytes.Equal(result.Data, []byte("null")) {
		return nil
	}
	return json.Unmarshal(result.Data, out)
}

// encodeQuery 将参数值编码为 URL 查询串。
func encodeQuery(params any) string {
	if params == nil {
		return ""
	}
	buf, err := json.Marshal(params)
	if err != nil {
		return ""
	}
	var raw map[string]any
	if err := json.Unmarshal(buf, &raw); err != nil {
		return ""
	}
	query := url.Values{}
	for key, value := range raw {
		switch v := value.(type) {
		case string:
			if v != "" {
				query.Set(key, v)
			}
		case float64:
			query.Set(key, strconv.FormatFloat(v, 'f', -1, 64))
		case bool:
			if v {
				query.Set(key, "true")
			}
		case nil:
		default:
			encoded, _ := json.Marshal(v)
			query.Set(key, string(encoded))
		}
	}
	return query.Encode()
}

// UserInfo 是用户接口返回的用户对象。
type UserInfo struct {
	// ID 是用户 ID。
	ID string `json:"id"`
	// Username 是用户名。
	Username string `json:"username"`
	// Nickname 是显示昵称。
	Nickname string `json:"nickname"`
	// Avatar 是头像地址。
	Avatar string `json:"avatar"`
	// Bot 表示是否为机器人账号。
	Bot bool `json:"bot"`
}

// FetchBotID 通过 /user/me 获取机器人身份。
func (c *Client) FetchBotID(ctx context.Context) (string, error) {
	var user UserInfo
	if err := c.Call(ctx, http.MethodGet, "/user/me", nil, &user); err != nil {
		return "", err
	}
	c.mu.Lock()
	c.botID = user.ID
	c.mu.Unlock()
	return user.ID, nil
}

// UploadAsset 上传媒体字节并返回资源地址。
func (c *Client) UploadAsset(ctx context.Context, name string, data []byte) (string, error) {
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	part, err := writer.CreateFormFile("file", name)
	if err != nil {
		return "", err
	}
	if _, err = part.Write(data); err != nil {
		return "", err
	}
	if err = writer.Close(); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, c.cfg.APIURL+"/asset/create", body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bot "+c.cfg.Token)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("Kook Asset Uploading Failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", err
	}
	var result envelope
	if err = json.Unmarshal(raw, &result); err != nil || result.Code != 0 {
		return "", fmt.Errorf("Kook Asset Uploading Failed: HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var payload struct {
		URL string `json:"url"`
	}
	if err = json.Unmarshal(result.Data, &payload); err != nil {
		return "", err
	}
	if payload.URL == "" {
		return "", errors.New("Kook Asset Upload Returned No URL")
	}
	return payload.URL, nil
}

// Download 下载远程媒体并限制大小。
func (c *Client) Download(ctx context.Context, fileURL string, maxBytes int64) ([]byte, error) {
	callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, fileURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Media Download Failed: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("Media Exceeded %d MB Limit", maxBytes>>20)
	}
	return data, nil
}

// StartGateway 启动网关循环，仅允许一次。
func (c *Client) StartGateway(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gatewayStarted {
		return errors.New("Kook Gateway Already Started")
	}
	c.gatewayStarted = true
	c.gatewayCtx = ctx
	c.wg.Add(1)
	go c.gatewayLoop()
	return nil
}

// gatewayLoop 以指数退避重连网关。
func (c *Client) gatewayLoop() {
	defer c.wg.Done()
	backoff := 2 * time.Second
	for c.gatewayCtx.Err() == nil {
		gwURL, err := c.fetchGatewayURL(c.gatewayCtx)
		if err != nil {
			slog.Warn("[KOOK]Gateway URL Fetch Failed", "err", err)
			if !sleepCtx(c.gatewayCtx, backoff) {
				return
			}
			backoff = min(backoff*2, 60*time.Second)
			continue
		}
		if err = c.runConnection(gwURL); err != nil {
			if errors.Is(err, errInvalidToken) {
				slog.Error("[KOOK]Auth Failed", "err", err)
				return
			}
			slog.Warn("[KOOK]Gateway Connection Lost", "err", err)
		}
		if !sleepCtx(c.gatewayCtx, backoff) {
			return
		}
		backoff = min(backoff*2, 60*time.Second)
	}
}

// errInvalidToken 标记必须停止重连的握手码。
var errInvalidToken = errors.New("Kook Token Invalid")

// fetchGatewayURL 获取网关地址并追加恢复参数。
func (c *Client) fetchGatewayURL(ctx context.Context) (string, error) {
	var payload struct {
		URL string `json:"url"`
	}
	if err := c.Call(ctx, http.MethodGet, "/gateway/index", map[string]any{"compress": 0}, &payload); err != nil {
		return "", err
	}
	if payload.URL == "" {
		return "", errors.New("Kook Gateway URL Empty")
	}
	c.mu.Lock()
	resume, sn, sessionID := c.resumable, c.lastSN, c.sessionID
	c.mu.Unlock()
	if resume && sessionID != "" {
		separator := "?"
		if strings.Contains(payload.URL, "?") {
			separator = "&"
		}
		payload.URL = fmt.Sprintf("%s%sresume=1&sn=%d&session_id=%s", payload.URL, separator, sn, url.QueryEscape(sessionID))
	}
	return payload.URL, nil
}

// runConnection 管理一次连接：握手、心跳与事件读取。
func (c *Client) runConnection(gwURL string) error {
	conn, _, err := c.wsDial.DialContext(c.gatewayCtx, gwURL, nil)
	if err != nil {
		return fmt.Errorf("Kook Gateway Dialing Failed: %w", err)
	}
	slog.Info("[KOOK]Gateway Connected")
	readDone := make(chan error, 1)
	go func() {
		defer close(readDone)
		for {
			_, data, readErr := conn.ReadMessage()
			if readErr != nil {
				readDone <- readErr
				return
			}
			if signal, decodeErr := decodeSignal(data); decodeErr == nil {
				if stop := c.handleSignal(signal); stop {
					_ = conn.Close()
					return
				}
			}
		}
	}()
	stopLocal := context.AfterFunc(c.ctx, func() { _ = conn.Close() })
	stopRemote := context.AfterFunc(c.gatewayCtx, func() { _ = conn.Close() })
	err = c.heartbeatLoop(conn, readDone)
	stopLocal()
	stopRemote()
	_ = conn.Close()
	<-readDone
	c.mu.Lock()
	authFailed := c.authFailed
	c.mu.Unlock()
	if authFailed {
		return errInvalidToken
	}
	return err
}

// decodeSignal 解码一个网关帧。
func decodeSignal(data []byte) (*gatewaySignal, error) {
	var signal gatewaySignal
	if err := json.Unmarshal(data, &signal); err != nil {
		return nil, err
	}
	return &signal, nil
}

// handleSignal 处理一个信号并按 sn 顺序缓冲事件。
func (c *Client) handleSignal(signal *gatewaySignal) bool {
	switch signal.S {
	case 1:
		var hello struct {
			Code      int    `json:"code"`
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(signal.D, &hello); err == nil && hello.Code != 0 {
			slog.Error("[KOOK]Handshake Failed", "code", hello.Code)
			c.mu.Lock()
			c.resumable, c.sessionID, c.lastSN = false, "", 0
			if hello.Code >= 40100 && hello.Code <= 40103 {
				c.authFailed = true
			}
			c.mu.Unlock()
			return true
		}
		c.mu.Lock()
		c.sessionID = hello.SessionID
		c.resumable = true
		c.mu.Unlock()
		slog.Info("[KOOK]Handshake Completed", "session_id", hello.SessionID)
	case 3:
		c.mu.Lock()
		c.lastPong = time.Now()
		c.mu.Unlock()
	case 5:
		slog.Info("[KOOK]Reconnect Required")
		return true
	case 0:
		if signal.SN <= 0 {
			return false
		}
		if c.enqueueSignal(signal.SN, signal.D) {
			c.dispatchPending()
		}
	}
	return false
}

// enqueueSignal 缓冲事件直到更早的 sn 全部到达。
func (c *Client) enqueueSignal(sn int, data json.RawMessage) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if sn <= c.lastSN {
		return false
	}
	if sn == c.lastSN+1 {
		c.next = append(c.next, data)
		return true
	}
	if c.buffer == nil {
		c.buffer = make(map[int]json.RawMessage)
	}
	c.buffer[sn] = data
	return false
}

// dispatchPending 按 sn 顺序分发缓冲的事件。
func (c *Client) dispatchPending() {
	for {
		c.mu.Lock()
		if len(c.next) == 0 {
			c.mu.Unlock()
			return
		}
		data := c.next[0]
		c.next = c.next[1:]
		c.lastSN++
		for {
			buffered, ok := c.buffer[c.lastSN+1]
			if !ok {
				break
			}
			delete(c.buffer, c.lastSN+1)
			c.next = append(c.next, buffered)
		}
		c.mu.Unlock()
		if c.onEvent != nil && json.Valid(data) {
			c.onEvent(data)
		}
	}
}

// heartbeatLoop 发送 ping，并在 pong 停滞时关闭连接。
func (c *Client) heartbeatLoop(conn *websocket.Conn, readDone <-chan error) error {
	interval := 30*time.Second + time.Duration(rand.Intn(11)-5)*time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	watchdog := time.NewTimer(interval + 15*time.Second)
	defer watchdog.Stop()
	var pingSentAt time.Time
	pending := false
	for {
		select {
		case <-c.ctx.Done():
			return c.ctx.Err()
		case <-c.gatewayCtx.Done():
			return c.gatewayCtx.Err()
		case err := <-readDone:
			return err
		case <-ticker.C:
			c.mu.Lock()
			sn := c.lastSN
			c.mu.Unlock()
			if err := conn.WriteJSON(gatewaySignal{S: 2, SN: sn}); err != nil {
				return fmt.Errorf("Kook Heartbeat Sending Failed: %w", err)
			}
			pingSentAt, pending = time.Now(), true
			watchdog.Reset(10 * time.Second)
		case <-watchdog.C:
			c.mu.Lock()
			serverPong := c.lastPong
			c.mu.Unlock()
			if pending && serverPong.Before(pingSentAt) {
				return errors.New("Kook Heartbeat Timed Out")
			}
			pending = false
			watchdog.Reset(interval)
		}
	}
}

// sleepCtx 睡眠指定时长，上下文结束时返回 false。
func sleepCtx(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
