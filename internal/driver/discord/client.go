package discord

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
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// Config 是 discord 驱动配置。
type Config struct {
	// Token 是用于 REST 和网关认证的机器人令牌。
	Token string `json:"token" yaml:"token"`
	// APIURL 是 REST 基础地址，自动附加版本号。
	APIURL string `json:"api_url" yaml:"api_url"`
	// HubChat 是混合模式中心频道 ID。
	HubChat string `json:"hub_chat" yaml:"hub_chat"`
	// Intents 是网关意图位掩码。
	Intents int `json:"intents" yaml:"intents"`
	// IgnoreBots 丢弃机器人和 webhook 发送的消息。
	IgnoreBots bool `json:"ignore_bots" yaml:"ignore_bots"`
	// MaxUploadMB 限制为转传而下载的媒体大小。
	MaxUploadMB int `json:"max_upload_mb" yaml:"max_upload_mb"`
}

// normalize 为 API 地址补充版本号并应用默认值。
func (c *Config) normalize() {
	c.APIURL = strings.TrimRight(strings.TrimSpace(c.APIURL), "/")
	if c.APIURL == "" {
		c.APIURL = "https://discord.com/api"
	}
	if !strings.HasSuffix(c.APIURL, "/v10") {
		c.APIURL += "/v10"
	}
	if c.Intents == 0 {
		c.Intents = defaultIntents
	}
	if c.MaxUploadMB <= 0 {
		c.MaxUploadMB = 10
	}
}

// maxUpload 将 MB 上限转换为字节数。
func (c *Config) maxUpload() int64 { return int64(c.MaxUploadMB) << 20 }

// defaultIntents 订阅服务器与私聊消息及其表情回应和消息内容。
const defaultIntents = 1 | 1<<9 | 1<<10 | 1<<12 | 1<<14 | 1<<15

// gatewayFrame 是网关帧的通用信封。
type gatewayFrame struct {
	// Op 是帧操作码。
	Op int `json:"op"`
	// T 是分发事件类型。
	T string `json:"t"`
	// S 是分发帧的序号。
	S int64 `json:"s"`
	// D 是帧负载。
	D json.RawMessage `json:"d"`
}

const (
	// opDispatch 是网关分发操作码。
	opDispatch = 0
	// opHeartbeat 是网关心跳操作码。
	opHeartbeat = 1
	// opIdentify 是网关识别操作码。
	opIdentify = 2
	// opResume 是网关恢复操作码。
	opResume = 6
	// opReconnect 是服务端请求重连的操作码。
	opReconnect = 7
	// opInvalidSession 是无效会话操作码。
	opInvalidSession = 9
	// opHello 是网关握手操作码。
	opHello = 10
	// opHeartbeatACK 是心跳确认操作码。
	opHeartbeatACK = 11
)

// Client 封装 discord REST API 和网关 WebSocket 生命周期。
type Client struct {
	// cfg 是规范化后的驱动配置。
	cfg *Config
	// onEvent 接收网关分发事件及其类型和负载。
	onEvent func(eventType string, data json.RawMessage)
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

	// mu 保护会话与心跳状态。
	mu sync.Mutex
	// writeMu 串行化网关写入。
	writeMu sync.Mutex
	// botID 是机器人用户 ID。
	botID string
	// sessionID 是当前网关会话 ID。
	sessionID string
	// lastSeq 是最后一次分发的序号。
	lastSeq int64
	// hbSentAt 是上次发送心跳的时间。
	hbSentAt time.Time
	// ackAt 是上次收到心跳确认的时间。
	ackAt time.Time

	// authFailed 记录认证失败的关闭码。
	authFailed bool
	// intentRefused 记录意图被拒绝的关闭码。
	intentRefused bool

	// gatewayStarted 标记网关循环正在运行。
	gatewayStarted bool
	// gatewayCtx 是运行中网关的上下文。
	gatewayCtx context.Context

	// sent 记录本机器人近期操作过的消息 ID 以抑制回声。
	sent sync.Map
}

// NewClient 用规范化配置和后台上下文构建客户端。
func NewClient(cfg *Config, onEvent func(string, json.RawMessage)) *Client {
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

// Call 调用 REST 接口，遇到限流时重试一次。
func (c *Client) Call(ctx context.Context, method, path string, params any, out any) error {
	result, err := c.callOnce(ctx, method, path, params)
	if err != nil {
		return err
	}
	if result.StatusCode == http.StatusTooManyRequests {
		var limit struct {
			RetryAfter float64 `json:"retry_after"`
		}
		_ = json.Unmarshal(result.Body, &limit)
		delay := time.Duration(limit.RetryAfter * float64(time.Second))
		if delay <= 0 || delay > 10*time.Second {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.ctx.Done():
			return c.ctx.Err()
		case <-time.After(delay + 100*time.Millisecond):
		}
		if result, err = c.callOnce(ctx, method, path, params); err != nil {
			return err
		}
	}
	if result.StatusCode < 200 || result.StatusCode >= 300 {
		return fmt.Errorf("Discord %s Request Failed: HTTP %d: %s", path, result.StatusCode, strings.TrimSpace(string(result.Body)))
	}
	if out == nil || len(result.Body) == 0 || bytes.Equal(result.Body, []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(result.Body, out); err != nil {
		return fmt.Errorf("Discord Response Parsing Failed: %w", err)
	}
	return nil
}

// callResult 是一次 REST 调用的原始结果。
type callResult struct {
	// StatusCode 是 HTTP 状态码。
	StatusCode int
	// Body 是响应体。
	Body []byte
}

// callOnce 执行一次不带重试的 REST 调用。
func (c *Client) callOnce(ctx context.Context, method, path string, params any) (callResult, error) {
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	var body io.Reader
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
		if params == nil {
			body = strings.NewReader("{}")
		} else {
			buf, err := json.Marshal(params)
			if err != nil {
				return callResult{}, err
			}
			body = bytes.NewReader(buf)
		}
	case http.MethodGet, http.MethodDelete:
		if params != nil {
			buf, err := json.Marshal(params)
			if err != nil {
				return callResult{}, err
			}
			slog.Warn("[Discord]Request Params Ignored", "path", path, "params", string(buf))
		}
	default:
		return callResult{}, fmt.Errorf("Unsupported Discord Method: %s", method)
	}
	req, err := http.NewRequestWithContext(callCtx, method, c.cfg.APIURL+"/"+strings.TrimLeft(path, "/"), body)
	if err != nil {
		return callResult{}, err
	}
	req.Header.Set("Authorization", "Bot "+c.cfg.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return callResult{}, fmt.Errorf("Discord API Requesting Failed: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return callResult{}, fmt.Errorf("Discord Response Reading Failed: %w", err)
	}
	return callResult{StatusCode: resp.StatusCode, Body: data}, nil
}

// MultipartCall 以 multipart 表单上传附件。
func (c *Client) MultipartCall(ctx context.Context, path, filename, mimeType string, data []byte, payload any, out any) error {
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	payloadField, err := writer.CreateFormField("payload_json")
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err = payloadField.Write(encoded); err != nil {
		return err
	}
	fileField, err := writer.CreateFormFile("files[0]", filename)
	if err != nil {
		return err
	}
	if _, err = fileField.Write(data); err != nil {
		return err
	}
	if err = writer.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, c.cfg.APIURL+"/"+strings.TrimLeft(path, "/"), body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bot "+c.cfg.Token)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("Discord Uploading Failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Discord %s Request Failed: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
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
		return errors.New("Discord Gateway Already Started")
	}
	c.gatewayStarted = true
	c.gatewayCtx = ctx
	c.wg.Add(1)
	go c.gatewayLoop()
	return nil
}

var (
	// errAuthFailed 标记必须停止重连的关闭码。
	errAuthFailed = errors.New("Discord Token Invalid")
	// errIntentRefused 标记意图被拒绝的关闭码。
	errIntentRefused = errors.New("Discord Intents Refused")
)

// gatewayLoop 以指数退避重连网关。
func (c *Client) gatewayLoop() {
	defer c.wg.Done()
	backoff := 2 * time.Second
	for c.gatewayCtx.Err() == nil {
		gwURL, err := c.fetchGatewayURL(c.gatewayCtx)
		if err != nil {
			slog.Warn("[Discord]Gateway URL Fetch Failed", "err", err)
			if !sleepCtx(c.gatewayCtx, backoff) {
				return
			}
			backoff = min(backoff*2, 60*time.Second)
			continue
		}
		if err = c.runConnection(gwURL); err != nil {
			switch {
			case errors.Is(err, errAuthFailed):
				slog.Error("[Discord]Auth Failed", "err", err)
				return
			case errors.Is(err, errIntentRefused):
				slog.Error("[Discord]Intents Refused", "err", err)
				return
			default:
				slog.Warn("[Discord]Gateway Connection Lost", "err", err)
			}
		}
		if !sleepCtx(c.gatewayCtx, backoff) {
			return
		}
		backoff = min(backoff*2, 60*time.Second)
	}
}

// fetchGatewayURL 获取网关地址并追加连接参数。
func (c *Client) fetchGatewayURL(ctx context.Context) (string, error) {
	var payload struct {
		URL string `json:"url"`
	}
	if err := c.Call(ctx, http.MethodGet, "/gateway/bot", nil, &payload); err != nil {
		return "", err
	}
	if payload.URL == "" {
		return "", errors.New("Discord Gateway URL Empty")
	}
	return strings.TrimRight(payload.URL, "/") + "/?v=10&encoding=json", nil
}

// runConnection 管理一次连接：握手、识别与事件读取。
func (c *Client) runConnection(gwURL string) error {
	conn, _, err := c.wsDial.DialContext(c.gatewayCtx, gwURL, nil)
	if err != nil {
		return fmt.Errorf("Discord Gateway Dialing Failed: %w", err)
	}
	slog.Info("[Discord]Gateway Connected")
	readDone := make(chan error, 1)
	hello := make(chan *gatewayFrame, 1)
	go func() {
		defer close(readDone)
		for {
			_, data, readErr := conn.ReadMessage()
			if readErr != nil {
				readDone <- readErr
				return
			}
			var frame gatewayFrame
			if decodeErr := json.Unmarshal(data, &frame); decodeErr != nil {
				continue
			}
			if frame.Op == opHello {
				select {
				case hello <- &frame:
				default:
				}
			}
			if stop := c.handleFrame(conn, &frame); stop {
				_ = conn.Close()
				return
			}
		}
	}()
	stopLocal := context.AfterFunc(c.ctx, func() { _ = conn.Close() })
	stopRemote := context.AfterFunc(c.gatewayCtx, func() { _ = conn.Close() })
	var errResult error
	select {
	case <-c.ctx.Done():
		errResult = c.ctx.Err()
	case <-c.gatewayCtx.Done():
		errResult = c.gatewayCtx.Err()
	case frame := <-hello:
		errResult = c.sessionLoop(conn, frame, readDone)
	case err := <-readDone:
		errResult = err
	}
	stopLocal()
	stopRemote()
	_ = conn.Close()
	readErr := <-readDone
	if errResult == nil || errors.Is(errResult, context.Canceled) || errors.Is(errResult, context.DeadlineExceeded) {
		if readErr != nil {
			errResult = readErr
		}
	}
	if closeCode, ok := websocketCloseCode(readErr); ok {
		c.mu.Lock()
		switch closeCode {
		case 4004:
			c.authFailed = true
		case 4010, 4013, 4014:
			c.intentRefused = true
		}
		c.mu.Unlock()
	}
	c.mu.Lock()
	authFailed, intentRefused := c.authFailed, c.intentRefused
	c.mu.Unlock()
	switch {
	case authFailed:
		return errAuthFailed
	case intentRefused:
		return errIntentRefused
	}
	return errResult
}

// sessionLoop 执行恢复或识别，然后发送心跳。
func (c *Client) sessionLoop(conn *websocket.Conn, hello *gatewayFrame, readDone <-chan error) error {
	var helloPayload struct {
		HeartbeatInterval int64 `json:"heartbeat_interval"`
	}
	_ = json.Unmarshal(hello.D, &helloPayload)
	interval := time.Duration(helloPayload.HeartbeatInterval) * time.Millisecond
	if interval <= 0 {
		interval = 45 * time.Second
	}
	c.mu.Lock()
	resume := c.sessionID != "" && c.lastSeq > 0
	sessionID, seq := c.sessionID, c.lastSeq
	c.mu.Unlock()
	if resume {
		slog.Info("[Discord]Session Resuming", "seq", seq)
		if err := c.writeFrame(conn, gatewayFrame{Op: opResume, D: mustJSON(map[string]any{"token": c.cfg.Token, "session_id": sessionID, "seq": seq})}); err != nil {
			return err
		}
	} else {
		if err := c.identify(conn); err != nil {
			return err
		}
	}
	select {
	case <-c.ctx.Done():
		return c.ctx.Err()
	case <-c.gatewayCtx.Done():
		return c.gatewayCtx.Err()
	case err := <-readDone:
		return err
	case <-time.After(time.Duration(float64(interval) * (0.3 + 0.5*rand.Float64()))):
	}
	if err := c.sendHeartbeat(conn); err != nil {
		return err
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	watchdog := time.NewTicker(interval)
	defer watchdog.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return c.ctx.Err()
		case <-c.gatewayCtx.Done():
			return c.gatewayCtx.Err()
		case err := <-readDone:
			return err
		case <-ticker.C:
			if err := c.sendHeartbeat(conn); err != nil {
				return err
			}
		case <-watchdog.C:
			c.mu.Lock()
			unacked := c.hbSentAt.After(c.ackAt) && time.Since(c.hbSentAt) > 3*interval/2
			c.mu.Unlock()
			if unacked {
				return errors.New("Discord Heartbeat Not Acked")
			}
		}
	}
}

// sendHeartbeat 发送一次携带最后序号的心跳。
func (c *Client) sendHeartbeat(conn *websocket.Conn) error {
	c.mu.Lock()
	seq := c.lastSeq
	c.hbSentAt = time.Now()
	c.mu.Unlock()
	return c.writeFrame(conn, gatewayFrame{Op: opHeartbeat, D: json.RawMessage(fmt.Sprintf("%d", seq))})
}

// identify 发送携带所配置意图的识别负载。
func (c *Client) identify(conn *websocket.Conn) error {
	return c.writeFrame(conn, gatewayFrame{Op: opIdentify, D: mustJSON(map[string]any{
		"token":      c.cfg.Token,
		"intents":    c.cfg.Intents,
		"properties": map[string]string{"os": "linux", "browser": "Relify", "device": "Relify"},
	})})
}

// writeFrame 在写锁下写入一个网关帧。
func (c *Client) writeFrame(conn *websocket.Conn, frame gatewayFrame) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return conn.WriteJSON(frame)
}

// handleFrame 处理一个网关帧。
func (c *Client) handleFrame(conn *websocket.Conn, frame *gatewayFrame) bool {
	switch frame.Op {
	case opDispatch:
		if frame.S > 0 {
			c.mu.Lock()
			c.lastSeq = frame.S
			c.mu.Unlock()
		}
		switch frame.T {
		case "READY":
			var payload struct {
				SessionID string `json:"session_id"`
				User      struct {
					ID string `json:"id"`
				} `json:"user"`
			}
			if err := json.Unmarshal(frame.D, &payload); err == nil {
				c.mu.Lock()
				c.sessionID, c.botID = payload.SessionID, payload.User.ID
				c.mu.Unlock()
				slog.Info("[Discord]Session Ready", "bot_id", payload.User.ID)
			}
		default:
			if c.onEvent != nil && frame.T != "" && json.Valid(frame.D) {
				c.onEvent(frame.T, frame.D)
			}
		}
	case opHeartbeat:
		_ = c.sendHeartbeat(conn)
	case opReconnect:
		slog.Info("[Discord]Reconnect Required")
		return true
	case opInvalidSession:
		var resumable bool
		_ = json.Unmarshal(frame.D, &resumable)
		c.mu.Lock()
		if !resumable {
			c.sessionID, c.lastSeq = "", 0
		}
		c.mu.Unlock()
		slog.Warn("[Discord]Session Invalidated", "resumable", resumable)
		return true
	case opHeartbeatACK:
		c.mu.Lock()
		c.ackAt = time.Now()
		c.mu.Unlock()
	}
	return false
}

// websocketCloseCode 从读取错误中提取网关关闭码。
func websocketCloseCode(err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) {
		return closeErr.Code, true
	}
	return 0, false
}

// mustJSON 序列化值，失败时回退为空对象。
func mustJSON(value any) json.RawMessage {
	buf, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage("{}")
	}
	return buf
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
