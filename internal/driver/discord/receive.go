package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"Relify/internal"
)

// handleDispatch 将网关分发事件路由到对应的处理函数。
func handleDispatch(ctx context.Context, api internal.API, client *Client, eventType string, data json.RawMessage) {
	if api == nil || client == nil || len(data) == 0 {
		return
	}
	switch eventType {
	case "MESSAGE_CREATE":
		handleMessageMessage(ctx, api, client, data)
	case "MESSAGE_UPDATE":
		handleMessageUpdate(ctx, api, client, data)
	case "MESSAGE_DELETE":
		handleMessageDelete(ctx, api, client, data)
	case "MESSAGE_REACTION_ADD":
		handleReaction(ctx, api, client, data, false)
	case "MESSAGE_REACTION_REMOVE":
		handleReaction(ctx, api, client, data, true)
	}
}

// handleMessageMessage 将 MESSAGE_CREATE 负载规范化为消息或通知事件。
func handleMessageMessage(ctx context.Context, api internal.API, client *Client, data json.RawMessage) {
	var message Message
	if err := json.Unmarshal(data, &message); err != nil {
		slog.Warn("[Discord]Message Parse Failed", "err", err)
		return
	}
	if message.ID == "" || message.ChannelID == "" || message.Author == nil {
		return
	}
	if message.Author.ID == client.BotID() {
		return
	}
	if message.WebhookID != "" && client.cfg.IgnoreBots {
		return
	}
	if message.Author.Bot && client.cfg.IgnoreBots {
		return
	}
	event := &internal.Event{
		ID:       message.ID,
		Type:     internal.TypeMessage,
		Time:     isoTime(message.Timestamp),
		Platform: "discord",
		RoomID:   message.ChannelID,
		Extra: internal.Properties{
			"discord_event": data,
		},
	}
	if message.GuildID == "" {
		event.Extra["direct"] = true
	} else {
		event.Extra["guild_id"] = message.GuildID
	}
	event.Sender = &internal.Sender{
		ID:   message.Author.ID,
		Name: message.Author.DisplayName(),
		Type: senderType(message.Author.Bot),
	}
	if message.MessageReference != nil && message.MessageReference.MessageID != "" {
		event.RefID = message.MessageReference.MessageID
	}
	if message.Type != 0 && message.Type != 19 && message.Type != 20 {
		if label, ok := systemMessageLabel(message.Type); ok {
			event.Type = internal.TypeNotice
			event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: label})
			if message.Type == 6 && event.RefID == "" && message.MessageReference != nil {
				event.RefID = message.MessageReference.MessageID
			}
			preserveRaw(event, data)
			api.Receive(ctx, event)
			return
		}
	}
	event.Segments = append(event.Segments, parseContent(message.Content, message.Mentions)...)
	for _, attachment := range message.Attachments {
		event.Segments = append(event.Segments, attachmentSegment(attachment))
	}
	if len(message.StickerItems) > 0 {
		names := make([]string, 0, len(message.StickerItems))
		for _, sticker := range message.StickerItems {
			names = append(names, sticker.Name)
		}
		event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: "[贴纸] " + strings.Join(names, ", ")})
	}
	if len(event.Segments) == 0 {
		return
	}
	preserveRaw(event, data)
	slog.Debug("[Discord]Message Normalized", "msg_id", message.ID, "type", message.Type)
	api.Receive(ctx, event)
}

// handleMessageUpdate 将 MESSAGE_UPDATE 负载规范化为编辑事件。
func handleMessageUpdate(ctx context.Context, api internal.API, client *Client, data json.RawMessage) {
	var message Message
	if err := json.Unmarshal(data, &message); err != nil {
		return
	}
	if message.ID == "" || message.ChannelID == "" || message.EditedTimestamp == "" {
		return
	}
	if message.Author != nil && (message.Author.ID == client.BotID() || (message.Author.Bot && client.cfg.IgnoreBots)) {
		return
	}
	if client.isSent(message.ID) {
		return
	}
	event := &internal.Event{
		ID:       fmt.Sprintf("edit_%s_%s", message.ID, message.EditedTimestamp),
		Type:     internal.TypeEdit,
		Time:     isoTime(message.EditedTimestamp),
		Platform: "discord",
		RoomID:   message.ChannelID,
		RefID:    message.ID,
		Extra:    internal.Properties{"discord_event": data},
	}
	if message.Author != nil {
		event.Sender = &internal.Sender{ID: message.Author.ID, Name: message.Author.DisplayName(), Type: senderType(message.Author.Bot)}
	}
	event.Segments = append(event.Segments, parseContent(message.Content, message.Mentions)...)
	for _, attachment := range message.Attachments {
		event.Segments = append(event.Segments, attachmentSegment(attachment))
	}
	if len(event.Segments) == 0 {
		return
	}
	preserveRaw(event, data)
	api.Receive(ctx, event)
}

// handleMessageDelete 将 MESSAGE_DELETE 负载规范化为撤回事件。
func handleMessageDelete(ctx context.Context, api internal.API, client *Client, data json.RawMessage) {
	var payload struct {
		ID        string `json:"id"`
		ChannelID string `json:"channel_id"`
		GuildID   string `json:"guild_id"`
	}
	if err := json.Unmarshal(data, &payload); err != nil || payload.ID == "" || payload.ChannelID == "" {
		return
	}
	if client.isSent(payload.ID) {
		return
	}
	api.Receive(ctx, &internal.Event{
		ID:       fmt.Sprintf("delete_%s_%d", payload.ID, time.Now().UnixNano()),
		Type:     internal.TypeRevoke,
		Time:     time.Now(),
		Platform: "discord",
		RoomID:   payload.ChannelID,
		RefID:    payload.ID,
		Sender:   &internal.Sender{ID: "discord", Name: "Discord", Type: internal.SenderSystem},
		Extra:    internal.Properties{"discord_event": data, "guild_id": payload.GuildID},
	})
}

// handleReaction 将表情回应添加与移除负载规范化为回应事件。
func handleReaction(ctx context.Context, api internal.API, client *Client, data json.RawMessage, removed bool) {
	var payload struct {
		UserID    string `json:"user_id"`
		ChannelID string `json:"channel_id"`
		MessageID string `json:"message_id"`
		GuildID   string `json:"guild_id"`
		Emoji     Emoji  `json:"emoji"`
		Member    *struct {
			User *User `json:"user"`
		} `json:"member"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return
	}
	if payload.MessageID == "" || payload.ChannelID == "" {
		return
	}
	if payload.UserID == client.BotID() {
		return
	}
	emoji := payload.Emoji.DisplayText()
	if emoji == "" {
		return
	}
	sender := &internal.Sender{ID: payload.UserID, Name: payload.UserID, Type: internal.SenderUser}
	if payload.Member != nil && payload.Member.User != nil {
		sender.ID = payload.Member.User.ID
		sender.Name = payload.Member.User.DisplayName()
		sender.Type = senderType(payload.Member.User.Bot)
	}
	segment := internal.Segment{Type: internal.SegReaction, Text: emoji}
	if removed {
		segment.Extra = internal.Properties{"remove": true}
	}
	suffix := "add"
	if removed {
		suffix = "remove"
	}
	api.Receive(ctx, &internal.Event{
		ID:       fmt.Sprintf("reaction_%s_%s_%s_%s", payload.MessageID, payload.UserID, strings.ReplaceAll(emoji, ":", ""), suffix),
		Type:     internal.TypeReaction,
		Time:     time.Now(),
		Platform: "discord",
		RoomID:   payload.ChannelID,
		RefID:    payload.MessageID,
		Sender:   sender,
		Segments: []internal.Segment{segment},
		Extra:    internal.Properties{"discord_event": data, "guild_id": payload.GuildID},
	})
}

// User 镜像在用的 discord 用户对象字段。
type User struct {
	// ID 是用户 ID。
	ID string `json:"id"`
	// Username 是用户名。
	Username string `json:"username"`
	// GlobalName 是全局显示名。
	GlobalName string `json:"global_name"`
	// Bot 表示是否为机器人账号。
	Bot bool `json:"bot"`
	// Avatar 是头像哈希。
	Avatar string `json:"avatar"`
}

// DisplayName 返回可用的最佳显示名。
func (u *User) DisplayName() string {
	return firstNonEmpty(u.GlobalName, u.Username, u.ID)
}

// AvatarURL 构建 CDN 头像地址。
func (u *User) AvatarURL() string {
	if u.Avatar == "" {
		return ""
	}
	return fmt.Sprintf("https://cdn.discordapp.com/avatars/%s/%s.png", u.ID, u.Avatar)
}

// senderType 将机器人标志映射为发送者类型。
func senderType(bot bool) internal.SenderType {
	if bot {
		return internal.SenderBot
	}
	return internal.SenderUser
}

// Emoji 镜像 discord 表情对象。
type Emoji struct {
	// ID 是自定义表情 ID，unicode 表情为空。
	ID string `json:"id"`
	// Name 是表情名称或 unicode 字符。
	Name string `json:"name"`
	// Animated 表示是否为动图自定义表情。
	Animated bool `json:"animated"`
}

// DisplayText 渲染跨平台可读的表情文本。
func (e Emoji) DisplayText() string {
	if e.ID == "" {
		return e.Name
	}
	if e.Animated {
		return ":a" + e.Name + ":"
	}
	return ":" + e.Name + ":"
}

// Attachment 镜像 discord 附件对象。
type Attachment struct {
	// ID 是附件 ID。
	ID string `json:"id"`
	// Filename 是原始文件名。
	Filename string `json:"filename"`
	// ContentType 是 MIME 类型。
	ContentType string `json:"content_type"`
	// Size 是文件大小（字节）。
	Size int64 `json:"size"`
	// URL 是下载地址。
	URL string `json:"url"`
	// Width 是媒体宽度（像素）。
	Width int `json:"width"`
	// Height 是媒体高度（像素）。
	Height int `json:"height"`
}

// MessageReference 镜像消息引用对象。
type MessageReference struct {
	// MessageID 是被引用的消息 ID。
	MessageID string `json:"message_id"`
	// ChannelID 是被引用的频道 ID。
	ChannelID string `json:"channel_id"`
	// GuildID 是被引用的服务器 ID。
	GuildID string `json:"guild_id"`
}

// Sticker 镜像在用的贴纸字段。
type Sticker struct {
	// ID 是贴纸 ID。
	ID string `json:"id"`
	// Name 是贴纸名称。
	Name string `json:"name"`
}

// Message 镜像在用的 discord 消息字段，未知字段保持原始形式。
type Message struct {
	// ID 是消息 ID。
	ID string `json:"id"`
	// ChannelID 是频道 ID。
	ChannelID string `json:"channel_id"`
	// GuildID 是服务器 ID，私聊时为空。
	GuildID string `json:"guild_id"`
	// Author 是消息作者。
	Author *User `json:"author"`
	// Content 是消息文本。
	Content string `json:"content"`
	// Timestamp 是 ISO 格式的发送时间。
	Timestamp string `json:"timestamp"`
	// EditedTimestamp 是 ISO 格式的编辑时间。
	EditedTimestamp string `json:"edited_timestamp"`
	// MentionEveryone 表示是否 @所有人。
	MentionEveryone bool `json:"mention_everyone"`
	// Mentions 列出被提及的用户。
	Mentions []User `json:"mentions"`
	// Attachments 列出消息附件。
	Attachments []Attachment `json:"attachments"`
	// Type 是消息系统类型。
	Type int `json:"type"`
	// MessageReference 在存在时引用被回复的消息。
	MessageReference *MessageReference `json:"message_reference"`
	// StickerItems 列出附带贴纸。
	StickerItems []Sticker `json:"sticker_items"`
	// WebhookID 标识 webhook 发送的消息。
	WebhookID string `json:"webhook_id"`
	// RawFields 为额外负载保留所有原始字段。
	RawFields map[string]json.RawMessage `json:"-"`
}

// UnmarshalJSON 解码消息并保留未知的原始字段。
func (m *Message) UnmarshalJSON(data []byte) error {
	type messageAlias Message
	var decoded messageAlias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*m = Message(decoded)
	m.RawFields = raw
	return nil
}

// mentionPattern 匹配形如 @!id 的 discord 提及标记。
var mentionPattern = regexp.MustCompile(`<@!?(\d+)>`)

// parseContent 将消息文本拆分为文本与提及分段。
func parseContent(content string, mentions []User) []internal.Segment {
	if content == "" {
		return nil
	}
	names := make(map[string]string, len(mentions))
	for _, user := range mentions {
		names[user.ID] = user.DisplayName()
	}
	matches := mentionPattern.FindAllStringSubmatchIndex(content, -1)
	if len(matches) == 0 {
		return []internal.Segment{{Type: internal.SegText, Text: content}}
	}
	var segments []internal.Segment
	position := 0
	for _, match := range matches {
		start, end := match[0], match[1]
		if start < position {
			continue
		}
		if start > position {
			segments = append(segments, internal.Segment{Type: internal.SegText, Text: content[position:start]})
		}
		id := content[match[2]:match[3]]
		segments = append(segments, internal.Segment{Type: internal.SegMention, ID: id, Text: firstNonEmpty(names[id], "@"+id)})
		position = end
	}
	if position < len(content) {
		segments = append(segments, internal.Segment{Type: internal.SegText, Text: content[position:]})
	}
	return segments
}

// attachmentSegment 按内容类型将附件转换为媒体分段。
func attachmentSegment(att Attachment) internal.Segment {
	info := &internal.FileInfo{
		ID:       att.ID,
		URL:      att.URL,
		Name:     att.Filename,
		MimeType: att.ContentType,
		Size:     att.Size,
		Width:    att.Width,
		Height:   att.Height,
	}
	switch {
	case strings.HasPrefix(att.ContentType, "image/"):
		return internal.Segment{Type: internal.SegImage, File: info}
	case strings.HasPrefix(att.ContentType, "video/"):
		return internal.Segment{Type: internal.SegVideo, File: info}
	case strings.HasPrefix(att.ContentType, "audio/"):
		return internal.Segment{Type: internal.SegAudio, File: info}
	default:
		return internal.Segment{Type: internal.SegFile, File: info}
	}
}

// systemMessageLabel 为系统消息类型渲染用户可见文本。
func systemMessageLabel(messageType int) (string, bool) {
	switch messageType {
	case 1:
		return "添加了用户", true
	case 2:
		return "移除了用户", true
	case 3:
		return "发起了通话", true
	case 4:
		return "更新了频道名称", true
	case 5:
		return "更新了频道图标", true
	case 6:
		return "置顶了一条消息", true
	case 7:
		return "加入了服务器", true
	case 8, 9, 10, 11, 12:
		return "为服务器提供了助力", true
	case 14, 15, 16, 17, 18:
		return "服务器助力状态更新", true
	case 21:
		return "开始了一个主题", true
	case 22:
		return "收到邀请提醒", true
	}
	return "", false
}

// isoTime 解析 ISO 时间戳，失败时回退为当前时间。
func isoTime(value string) time.Time {
	if value == "" {
		return time.Now()
	}
	if parsed, err := time.Parse(time.RFC3339, value); err == nil {
		return parsed
	}
	return time.Now()
}

// preserveRaw 将原始分发负载存入事件 extra。
func preserveRaw(event *internal.Event, data json.RawMessage) {
	if event.Extra == nil {
		event.Extra = make(internal.Properties)
	}
	event.Extra["discord_event"] = json.RawMessage(data)
}
