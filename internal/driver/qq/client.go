package qq

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// Config 是 QQ 官方机器人驱动配置。
type Config struct {
	// AppID 是 QQ 开放平台下发的机器人 AppID。
	AppID string `json:"app_id" yaml:"app_id"`
	// AppSecret 是用于换取动态 access token 的密钥。
	AppSecret string `json:"app_secret" yaml:"app_secret"`
	// APIURL 是 REST 基础 URL，沙箱环境使用独立主机。
	APIURL string `json:"api_url" yaml:"api_url"`
	// HubChat 是混列模式的 hub 房间，可带类型前缀。
	HubChat string `json:"hub_chat" yaml:"hub_chat"`
	// HubChatType 选择 hub 房间类型：group、c2c 或 guild。
	HubChatType string `json:"hub_chat_type" yaml:"hub_chat_type"`
	// Intents 是网关订阅的事件位掩码。
	Intents int64 `json:"intents" yaml:"intents"`
	// IgnoreBots 丢弃其他机器人发送的频道消息。
	IgnoreBots bool `json:"ignore_bots" yaml:"ignore_bots"`
}

// normalize 裁剪 API URL 并应用默认 intents 与 hub 类型。
func (c *Config) normalize() {
	c.APIURL = strings.TrimRight(strings.TrimSpace(c.APIURL), "/")
	if c.APIURL == "" {
		c.APIURL = "https://api.sgroup.qq.com"
	}
	c.HubChatType = strings.ToLower(strings.TrimSpace(c.HubChatType))
	switch c.HubChatType {
	case "group", "c2c", "guild":
	default:
		c.HubChatType = "group"
	}
	if c.Intents <= 0 {
		c.Intents = defaultIntents
	}
}

const (
	// intentGuilds 是 GUILDS 意图位。
	intentGuilds int64 = 1 << 0
	// intentGuildMembers 是 GUILD_MEMBERS 意图位。
	intentGuildMembers int64 = 1 << 1
	// intentGuildMessages 是 GUILD_MESSAGES 意图位。
	intentGuildMessages int64 = 1 << 9
	// intentGuildReactions 是 GUILD_MESSAGE_REACTIONS 意图位。
	intentGuildReactions int64 = 1 << 10
	// intentDirectMessage 是 DIRECT_MESSAGE 意图位。
	intentDirectMessage int64 = 1 << 12
	// intentGroupAndC2C 是 GROUP_AND_C2C_EVENT 意图位。
	intentGroupAndC2C int64 = 1 << 25
	// intentPublicGuildMessages 是 PUBLIC_GUILD_MESSAGES 意图位。
	intentPublicGuildMessages int64 = 1 << 30
)

// defaultIntents 订阅无需额外审批的公域频道、群聊与单聊事件。
const defaultIntents = intentGuilds | intentGroupAndC2C | intentPublicGuildMessages

const (
	// opDispatch 是网关分发操作码。
	opDispatch = 0
	// opHeartbeat 是网关心跳操作码。
	opHeartbeat = 1
	// opIdentify 是网关鉴权操作码。
	opIdentify = 2
	// opResume 是网关会话恢复操作码。
	opResume = 6
	// opReconnect 是服务端要求重连的操作码。
	opReconnect = 7
	// opInvalidSession 是会话失效操作码。
	opInvalidSession = 9
	// opHello 是网关握手操作码。
	opHello = 10
	// opHeartbeatAck 是心跳确认操作码。
	opHeartbeatAck = 11
)

const (
	// closeAuthFailed 是鉴权失败时的关闭码。
	closeAuthFailed = 4004
	// closeNoResumeA 是表示会话无法恢复的关闭码。
	closeNoResumeA = 9001
	// closeNoResumeB 是表示会话无法恢复的关闭码。
	closeNoResumeB = 9005
)

// errQQAuth 标记必须停止重连尝试的关闭码。
var errQQAuth = errors.New("QQ Auth Failed")

// gatewayFrame 是网关信号的通用信封。
type gatewayFrame struct {
	// Op 是信号操作码。
	Op int `json:"op"`
	// D 是信号载荷。
	D json.RawMessage `json:"d,omitempty"`
	// S 是分发信号的序列号。
	S int64 `json:"s,omitempty"`
	// T 是分发事件类型。
	T string `json:"t,omitempty"`
	// ID 是扩展信号 ID。
	ID string `json:"id,omitempty"`
}

// Client 封装 QQ REST API 与 WebSocket 网关生命周期。
type Client struct {
	// cfg 是规范化后的驱动配置。
	cfg *Config
	// onEvent 接收网关分发事件及其类型与载荷。
	onEvent func(eventType string, data json.RawMessage)
	// http 是 REST HTTP 客户端。
	http *http.Client
	// wsDial 是网关的 WebSocket 拨号器。
	wsDial *websocket.Dialer
	// tokenURL 是动态 token 端点，本地测试时可覆盖。
	tokenURL string
	// ctx 是客户端生命周期上下文。
	ctx context.Context
	// cancel 取消客户端生命周期上下文。
	cancel context.CancelFunc
	// wg 跟踪后台 goroutine。
	wg sync.WaitGroup
	// mu 保护会话、token 与机器人身份字段。
	mu sync.Mutex
	// token 是缓存的 access token。
	token string
	// tokenExpiry 是 access token 的刷新期限。
	tokenExpiry time.Time
	// botID 是机器人用户 ID。
	botID string
	// sessionID 是当前网关会话 ID。
	sessionID string
	// lastSeq 是最后一次分发的序列号。
	lastSeq int64
	// resumable 表示是否可以恢复会话。
	resumable bool
	// hbInterval 是服务端要求的心跳间隔。
	hbInterval time.Duration
	// lastHbSent 是上一次心跳发送时间。
	lastHbSent time.Time
	// lastAck 是上一次心跳确认到达时间。
	lastAck time.Time
	// tokenMu 串行化 token 刷新。
	tokenMu sync.Mutex
	// writeMu 串行化网关写入。
	writeMu sync.Mutex
	// gatewayStarted 标记网关循环正在运行。
	gatewayStarted bool
	// gatewayCtx 是运行中网关的上下文。
	gatewayCtx context.Context
	// baseBackoff 是初始重连退避时长。
	baseBackoff time.Duration
	// sent 记录近期本端操作过的消息 ID，用于抑制回声。
	sent sync.Map
	// dmGuilds 将频道私信频道映射到其来源服务器 ID。
	dmGuilds sync.Map
	// lastMsgs 按房间保存最新入站消息作为被动回复锚点。
	lastMsgs sync.Map
	// replySeq 按 msg_id 统计被动回复次数以递增 msg_seq。
	replySeq sync.Map
}

// defaultTokenURL 是官方动态 token 端点。
var defaultTokenURL = "https://bots.qq.com/app/getAppAccessToken"

// NewClient 以规范化配置和生命周期上下文构建客户端。
func NewClient(cfg *Config, onEvent func(eventType string, data json.RawMessage)) *Client {
	cfg.normalize()
	ctx, cancel := context.WithCancel(context.Background())
	return &Client{
		cfg:         cfg,
		onEvent:     onEvent,
		http:        &http.Client{Timeout: 60 * time.Second},
		wsDial:      &websocket.Dialer{HandshakeTimeout: 15 * time.Second},
		tokenURL:    defaultTokenURL,
		ctx:         ctx,
		cancel:      cancel,
		baseBackoff: 2 * time.Second,
	}
}

// Close 取消客户端并等待网关 goroutine 结束。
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

// FetchBotID 通过 /users/@me 获取机器人身份。
func (c *Client) FetchBotID(ctx context.Context) (string, error) {
	var bot struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	}
	if err := c.Call(ctx, http.MethodGet, "/users/@me", nil, &bot); err != nil {
		return "", err
	}
	if bot.ID == "" {
		return "", errors.New("QQ Bot ID Fetch Returned Empty")
	}
	c.mu.Lock()
	c.botID = bot.ID
	c.mu.Unlock()
	return bot.ID, nil
}

// markSent 记录一条由本端操作的消息 ID。
func (c *Client) markSent(msgID string) {
	if msgID != "" {
		c.sent.Store(msgID, time.Now())
	}
}

// isSent 报告本端近期是否操作过该消息。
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

// rememberDM 记住频道私信频道的来源服务器。
func (c *Client) rememberDM(channelID, guildID string) {
	if channelID != "" && guildID != "" {
		c.dmGuilds.Store(channelID, guildID)
	}
}

// dmGuild 返回频道私信频道的来源服务器 ID。
func (c *Client) dmGuild(channelID string) string {
	if value, ok := c.dmGuilds.Load(channelID); ok {
		guild, _ := value.(string)
		return guild
	}
	return ""
}

// passiveMsg 是单个房间的被动回复锚点。
type passiveMsg struct {
	// msgID 是最新入站消息 ID。
	msgID string
	// at 是消息到达时间。
	at time.Time
}

// rememberMsg 保存房间的最新入站消息。
func (c *Client) rememberMsg(roomID, msgID string) {
	if roomID == "" || msgID == "" {
		return
	}
	c.lastMsgs.Store(roomID, passiveMsg{msgID: msgID, at: time.Now()})
}

// lastMsg 在被动回复锚点仍有效时返回它。
func (c *Client) lastMsg(roomID string) (string, bool) {
	value, ok := c.lastMsgs.Load(roomID)
	if !ok {
		return "", false
	}
	msg := value.(passiveMsg)
	ttl := 5 * time.Minute
	if strings.HasPrefix(roomID, "c2c:") {
		ttl = time.Hour
	}
	if time.Since(msg.at) > ttl {
		c.lastMsgs.Delete(roomID)
		return "", false
	}
	return msg.msgID, true
}

// seqCounter 统计单个 msg_id 的被动回复次数。
type seqCounter struct {
	// mu 保护计数器。
	mu sync.Mutex
	// n 是下一个 msg_seq 值。
	n int
	// at 是用于重置计数器的窗口起点。
	at time.Time
}

// nextReplySeq 返回被动回复的下一个 msg_seq。
func (c *Client) nextReplySeq(msgID string) int {
	value, _ := c.replySeq.LoadOrStore(msgID, &seqCounter{at: time.Now()})
	counter := value.(*seqCounter)
	counter.mu.Lock()
	defer counter.mu.Unlock()
	if time.Since(counter.at) > 10*time.Minute {
		counter.n, counter.at = 0, time.Now()
	}
	counter.n++
	return counter.n
}

// accessToken 返回缓存的或新获取的 access token。
func (c *Client) accessToken(ctx context.Context) (string, error) {
	if token, ok := c.cachedToken(); ok {
		return token, nil
	}
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if token, ok := c.cachedToken(); ok {
		return token, nil
	}
	token, expiry, err := c.fetchToken(ctx)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	c.token, c.tokenExpiry = token, expiry
	c.mu.Unlock()
	return token, nil
}

// cachedToken 在 token 未过期时返回它。
func (c *Client) cachedToken() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.tokenExpiry) {
		return c.token, true
	}
	return "", false
}

// fetchToken 用应用凭据换取新的 access token。
func (c *Client) fetchToken(ctx context.Context) (string, time.Time, error) {
	buf, err := json.Marshal(map[string]string{"appId": c.cfg.AppID, "clientSecret": c.cfg.AppSecret})
	if err != nil {
		return "", time.Time{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, bytes.NewReader(buf))
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("Access Token Fetching Failed: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", time.Time{}, err
	}
	var payload struct {
		AccessToken string          `json:"access_token"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
		Code        int             `json:"code"`
		Message     string          `json:"message"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return "", time.Time{}, fmt.Errorf("Access Token Response Parsing Failed: %w", err)
	}
	if payload.AccessToken == "" {
		return "", time.Time{}, fmt.Errorf("Access Token Fetching Failed: code=%d %s", payload.Code, payload.Message)
	}
	seconds := 7200
	if len(payload.ExpiresIn) > 0 {
		if value, err := strconv.Atoi(strings.Trim(string(payload.ExpiresIn), `"`)); err == nil && value > 0 {
			seconds = value
		}
	}
	margin := time.Duration(seconds-60) * time.Second
	if margin < time.Minute {
		margin = time.Minute
	}
	return payload.AccessToken, time.Now().Add(margin), nil
}

// invalidateToken 在鉴权失败后清除缓存的 token。
func (c *Client) invalidateToken() {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	c.mu.Lock()
	c.token, c.tokenExpiry = "", time.Time{}
	c.mu.Unlock()
}

// Call 调用 REST 端点，遇到 401 时刷新 token 重试。
func (c *Client) Call(ctx context.Context, method, endpoint string, params any, out any) error {
	return c.call(ctx, method, endpoint, params, out, false)
}

// call 是 Call 使用的单次 REST 调用。
func (c *Client) call(ctx context.Context, method, endpoint string, params any, out any, retried bool) error {
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	endpoint = strings.TrimLeft(endpoint, "/")
	var body []byte
	if params != nil && method != http.MethodGet {
		buf, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("Request Marshaling Failed: %w", err)
		}
		body = buf
	}
	token, err := c.accessToken(callCtx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(callCtx, method, c.cfg.APIURL+"/"+endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "QQBot "+token)
	req.Header.Set("X-Union-Appid", c.cfg.AppID)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized && !retried {
		c.invalidateToken()
		return c.call(ctx, method, endpoint, params, out, true)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("QQ API Request Failed: %s %s HTTP %d %s", method, endpoint, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// StartGateway 运行网关循环，直到上下文结束或鉴权失败。
func (c *Client) StartGateway(ctx context.Context) error {
	c.mu.Lock()
	if c.gatewayStarted {
		c.mu.Unlock()
		return errors.New("QQ Gateway Already Started")
	}
	c.gatewayStarted, c.gatewayCtx = true, ctx
	backoff := c.baseBackoff
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.gatewayStarted = false
		c.mu.Unlock()
	}()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		gwURL, err := c.fetchGatewayURL(ctx)
		if err == nil {
			err = c.runConnection(gwURL)
		}
		if err != nil {
			if errors.Is(err, errQQAuth) {
				slog.Error("[QQ]Auth Failed", "err", err)
				return err
			}
			slog.Warn("[QQ]Gateway Connection Lost", "err", err)
		}
		if !sleepCtx(ctx, backoff) {
			return ctx.Err()
		}
		backoff = min(backoff*2, 60*time.Second)
	}
}

// fetchGatewayURL 获取网关 URL，必要时附加会话恢复参数。
func (c *Client) fetchGatewayURL(ctx context.Context) (string, error) {
	var payload struct {
		URL string `json:"url"`
	}
	if err := c.Call(ctx, http.MethodGet, "/gateway/bot", nil, &payload); err != nil {
		return "", err
	}
	if payload.URL == "" {
		return "", errors.New("QQ Gateway URL Empty")
	}
	return payload.URL, nil
}

// runConnection 管理单个连接：握手、心跳与事件读取。
func (c *Client) runConnection(gwURL string) error {
	conn, _, err := c.wsDial.DialContext(c.gatewayCtx, gwURL, nil)
	if err != nil {
		return fmt.Errorf("Gateway Dialing Failed: %w", err)
	}
	slog.Info("[QQ]Gateway Connected")
	helloCh := make(chan time.Duration, 1)
	readDone := make(chan error, 1)
	go func() {
		for {
			_, data, readErr := conn.ReadMessage()
			if readErr != nil {
				readDone <- readErr
				return
			}
			if stop := c.handleFrame(data, helloCh); stop {
				readDone <- nil
				_ = conn.Close()
				return
			}
		}
	}()

	stopLocal := context.AfterFunc(c.ctx, func() { _ = conn.Close() })
	stopRemote := context.AfterFunc(c.gatewayCtx, func() { _ = conn.Close() })
	err = c.sessionLoop(conn, helloCh, readDone)
	stopLocal()
	stopRemote()
	_ = conn.Close()
	select {
	case readErr := <-readDone:
		if err == nil {
			err = readErr
		}
	default:
	}
	return c.classifyClose(err)
}

// classifyClose 将关闭码映射为鉴权失败或会话重置。
func (c *Client) classifyClose(err error) error {
	if err == nil {
		return nil
	}
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) {
		switch closeErr.Code {
		case closeAuthFailed:
			c.invalidateToken()
			c.resetSession()
			return errQQAuth
		case closeNoResumeA, closeNoResumeB:
			c.resetSession()
			slog.Warn("[QQ]Session Unresumable", "code", closeErr.Code)
		}
	}
	return err
}

// resetSession 清空会话，使下次连接执行鉴权。
func (c *Client) resetSession() {
	c.mu.Lock()
	c.sessionID, c.lastSeq, c.resumable = "", 0, false
	c.mu.Unlock()
}

// handleFrame 处理单个网关信号。
func (c *Client) handleFrame(data []byte, helloCh chan<- time.Duration) bool {
	var frame gatewayFrame
	if err := json.Unmarshal(data, &frame); err != nil {
		return false
	}
	switch frame.Op {
	case opHello:
		var payload struct {
			HeartbeatInterval int64 `json:"heartbeat_interval"`
		}
		_ = json.Unmarshal(frame.D, &payload)
		interval := time.Duration(payload.HeartbeatInterval) * time.Millisecond
		if interval <= 0 {
			interval = 45 * time.Second
		}
		c.mu.Lock()
		c.hbInterval = interval
		c.mu.Unlock()
		select {
		case helloCh <- interval:
		default:
		}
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
					ID       string `json:"id"`
					Username string `json:"username"`
				} `json:"user"`
			}
			_ = json.Unmarshal(frame.D, &payload)
			c.mu.Lock()
			c.sessionID, c.botID, c.resumable = payload.SessionID, payload.User.ID, true
			c.mu.Unlock()
			slog.Info("[QQ]Gateway Ready", "session_id", payload.SessionID, "bot", payload.User.Username)
		case "RESUMED":
			slog.Info("[QQ]Session Resumed")
		default:
			c.onEvent(frame.T, frame.D)
		}
	case opReconnect:
		slog.Info("[QQ]Reconnect Required")
		return true
	case opInvalidSession:
		slog.Warn("[QQ]Session Invalidated")
		c.resetSession()
		return true
	case opHeartbeatAck:
		c.mu.Lock()
		c.lastAck = time.Now()
		c.mu.Unlock()
	}
	return false
}

// sessionLoop 发送心跳并监视心跳超时。
func (c *Client) sessionLoop(conn *websocket.Conn, helloCh <-chan time.Duration, readDone <-chan error) error {
	var interval time.Duration
	select {
	case interval = <-helloCh:
	case err := <-readDone:
		return err
	case <-c.ctx.Done():
		return c.ctx.Err()
	case <-c.gatewayCtx.Done():
		return c.gatewayCtx.Err()
	}
	if err := c.startSession(conn); err != nil {
		return err
	}
	if interval <= 0 {
		interval = 45 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			c.mu.Lock()
			stale := c.lastHbSent.After(c.lastAck) && time.Since(c.lastHbSent) > interval+interval/2
			c.lastHbSent = time.Now()
			seq := c.lastSeq
			c.mu.Unlock()
			if stale {
				return errors.New("QQ Heartbeat Timed Out")
			}
			sequence := "null"
			if seq > 0 {
				sequence = fmt.Sprintf("%d", seq)
			}
			if err := c.writeFrame(conn, gatewayFrame{Op: opHeartbeat, D: json.RawMessage(sequence)}); err != nil {
				return err
			}
		case err := <-readDone:
			return err
		case <-c.ctx.Done():
			return c.ctx.Err()
		case <-c.gatewayCtx.Done():
			return c.gatewayCtx.Err()
		}
	}
}

// startSession 在可能时发送会话恢复，否则发送鉴权。
func (c *Client) startSession(conn *websocket.Conn) error {
	c.mu.Lock()
	resume, sessionID, seq := c.resumable, c.sessionID, c.lastSeq
	c.mu.Unlock()
	if resume && sessionID != "" {
		token, err := c.sessionToken()
		if err != nil {
			return err
		}
		slog.Info("[QQ]Session Resuming", "session_id", sessionID, "seq", seq)
		return c.writeFrame(conn, gatewayFrame{Op: opResume, D: mustJSON(map[string]any{
			"token":      "QQBot " + token,
			"session_id": sessionID,
			"seq":        seq,
		})})
	}
	return c.identify(conn)
}

// sessionToken 为握手获取 access token。
func (c *Client) sessionToken() (string, error) {
	ctx, cancel := context.WithTimeout(c.gatewayCtx, 15*time.Second)
	defer cancel()
	token, err := c.accessToken(ctx)
	if err != nil {
		return "", fmt.Errorf("Access Token Fetching Failed: %w", err)
	}
	return token, nil
}

// identify 按配置的 intents 发送鉴权载荷。
func (c *Client) identify(conn *websocket.Conn) error {
	token, err := c.sessionToken()
	if err != nil {
		return err
	}
	return c.writeFrame(conn, gatewayFrame{Op: opIdentify, D: mustJSON(map[string]any{
		"token":      "QQBot " + token,
		"intents":    c.cfg.Intents,
		"shard":      []int{0, 1},
		"properties": map[string]string{"$os": "linux", "$browser": "Relify", "$device": "Relify"},
	})})
}

// writeFrame 在写锁下写入一个网关帧。
func (c *Client) writeFrame(conn *websocket.Conn, frame gatewayFrame) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return conn.WriteMessage(websocket.TextMessage, data)
}

// mustJSON 序列化一个值，失败时回退为 null。
func mustJSON(value any) json.RawMessage {
	data, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage("null")
	}
	return data
}

// sleepCtx 睡眠指定时长，上下文结束时返回 false。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
