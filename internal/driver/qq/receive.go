package qq

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"regexp"
	"strings"
	"time"

	"Relify/internal"
)

// eventUser 是频道消息载荷中的用户条目。
type eventUser struct {
	// ID 是用户 ID。
	ID string `json:"id"`
	// Username 是用户名。
	Username string `json:"username"`
	// Bot 表示机器人账号。
	Bot bool `json:"bot"`
	// Avatar 是头像 URL。
	Avatar string `json:"avatar"`
}

// eventAttachment 是消息载荷中的附件条目。
type eventAttachment struct {
	// ID 是附件 ID。
	ID string `json:"id"`
	// Filename 是原始文件名。
	Filename string `json:"filename"`
	// ContentType 是 MIME 类型。
	ContentType string `json:"content_type"`
	// URL 是下载 URL。
	URL string `json:"url"`
	// Size 是文件大小（字节）。
	Size int64 `json:"size"`
	// Width 是媒体宽度（像素）。
	Width int `json:"width"`
	// Height 是媒体高度（像素）。
	Height int `json:"height"`
}

// guildPayload 是频道消息与频道私信消息的载荷。
type guildPayload struct {
	// ID 是消息 ID。
	ID string `json:"id"`
	// Content 是带提及标记的消息文本。
	Content string `json:"content"`
	// Timestamp 是平台时间戳字符串。
	Timestamp string `json:"timestamp"`
	// ChannelID 是频道 ID。
	ChannelID string `json:"channel_id"`
	// GuildID 是服务器 ID。
	GuildID string `json:"guild_id"`
	// SrcGuildID 是频道私信的来源服务器 ID。
	SrcGuildID string `json:"src_guild_id"`
	// Author 是消息作者。
	Author eventUser `json:"author"`
	// Mentions 列出被提及的用户。
	Mentions []eventUser `json:"mentions"`
	// Attachments 列出消息附件。
	Attachments []eventAttachment `json:"attachments"`
	// MessageReference 在存在时引用被引用的消息。
	MessageReference *struct {
		MessageID string `json:"message_id"`
	} `json:"message_reference"`
}

// openPayload 是群聊与单聊消息的载荷。
type openPayload struct {
	// ID 是消息 ID。
	ID string `json:"id"`
	// Content 是消息文本。
	Content string `json:"content"`
	// Timestamp 是平台时间戳字符串。
	Timestamp string `json:"timestamp"`
	// GroupOpenID 是群 openid。
	GroupOpenID string `json:"group_openid"`
	// UserOpenID 是对端用户 openid。
	UserOpenID string `json:"user_openid"`
	// Author 携带 openid 字段描述作者。
	Author struct {
		ID           string `json:"id"`
		UserOpenID   string `json:"user_openid"`
		MemberOpenID string `json:"member_openid"`
	} `json:"author"`
	// Attachments 列出消息附件。
	Attachments []eventAttachment `json:"attachments"`
}

// deletePayload 是消息删除事件的载荷。
type deletePayload struct {
	// Message 标识被删除的消息。
	Message struct {
		ID        string `json:"id"`
		ChannelID string `json:"channel_id"`
		GuildID   string `json:"guild_id"`
	} `json:"message"`
	// OpUser 标识操作者。
	OpUser struct {
		ID string `json:"id"`
	} `json:"op_user"`
}

// reactionPayload 是频道消息回应事件的载荷。
type reactionPayload struct {
	// ChannelID 是频道 ID。
	ChannelID string `json:"channel_id"`
	// UserID 是回应者用户 ID。
	UserID string `json:"user_id"`
	// UserInfo 在提供时携带用户 ID。
	UserInfo *struct {
		ID string `json:"id"`
	} `json:"user_info"`
	// Target 标识被回应的消息。
	Target struct {
		ID          string `json:"id"`
		MessageInfo *struct {
			MessageID string `json:"message_id"`
		} `json:"message_info"`
	} `json:"target"`
	// Emoji 是回应表情描述符。
	Emoji struct {
		ID   string `json:"id"`
		Type int    `json:"type"`
	} `json:"emoji"`
}

// managePayload 是好友与群机器人管理事件的载荷。
type managePayload struct {
	// Timestamp 是事件时间戳字符串。
	Timestamp string `json:"timestamp"`
	// OpenID 是受影响用户的 openid。
	OpenID string `json:"openid"`
	// GroupOpenID 是受影响群的 openid。
	GroupOpenID string `json:"group_openid"`
	// OpMemberOpenID 是操作成员的 openid。
	OpMemberOpenID string `json:"op_member_openid"`
}

// mentionPattern 匹配形如 @!id 的频道提及标记。
var mentionPattern = regexp.MustCompile(`<@!?(\w+)>`)

// handleEvent 将网关分发路由到匹配的投递辅助函数。
func handleEvent(ctx context.Context, api internal.API, client *Client, eventType string, data json.RawMessage) {
	switch eventType {
	case "AT_MESSAGE_CREATE", "MESSAGE_CREATE":
		deliverGuild(ctx, api, client, data, false)
	case "DIRECT_MESSAGE_CREATE":
		deliverGuild(ctx, api, client, data, true)
	case "GROUP_AT_MESSAGE_CREATE":
		deliverOpen(ctx, api, client, data, true)
	case "C2C_MESSAGE_CREATE":
		deliverOpen(ctx, api, client, data, false)
	case "MESSAGE_DELETE", "PUBLIC_MESSAGE_DELETE":
		deliverDelete(ctx, api, client, data, roomGuild)
	case "DIRECT_MESSAGE_DELETE":
		deliverDelete(ctx, api, client, data, roomDM)
	case "MESSAGE_REACTION_ADD":
		deliverReaction(ctx, api, client, data, false)
	case "MESSAGE_REACTION_REMOVE":
		deliverReaction(ctx, api, client, data, true)
	case "FRIEND_ADD", "FRIEND_DEL":
		deliverFriendManage(ctx, api, client, data, eventType)
	case "GROUP_ADD_ROBOT", "GROUP_DEL_ROBOT":
		deliverGroupManage(ctx, api, client, data, eventType)
	default:
		slog.Debug("[QQ]Event Ignored", "type", eventType)
	}
}

// deliverGuild 规范化频道消息与频道私信消息。
func deliverGuild(ctx context.Context, api internal.API, client *Client, data json.RawMessage, dm bool) {
	var payload guildPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		slog.Warn("[QQ]Guild Message Parse Failed", "err", err)
		return
	}
	if payload.ID == "" || payload.Author.ID == client.BotID() || client.isSent(payload.ID) {
		return
	}
	if payload.Author.Bot && client.cfg.IgnoreBots {
		return
	}
	roomPrefix := roomGuild
	if dm {
		roomPrefix = roomDM
		if guild := firstNonEmpty(payload.SrcGuildID, payload.GuildID); guild != "" {
			client.rememberDM(payload.ChannelID, guild)
		}
	}
	roomID := roomPrefix + payload.ChannelID
	client.rememberMsg(roomID, payload.ID)
	event := &internal.Event{
		ID:       payload.ID,
		Type:     internal.TypeMessage,
		Time:     parseTime(payload.Timestamp),
		Platform: "qq",
		RoomID:   roomID,
		Sender: &internal.Sender{
			ID:     payload.Author.ID,
			Name:   firstNonEmpty(payload.Author.Username, payload.Author.ID),
			Avatar: normalizeURL(payload.Author.Avatar),
			Type:   senderType(payload.Author.Bot),
		},
		Extra: internal.Properties{},
	}
	if payload.GuildID != "" {
		event.Extra["guild_id"] = payload.GuildID
	}
	event.Segments = contentSegments(payload.Content, payload.Mentions)
	event.Segments = append(event.Segments, attachmentSegments(payload.Attachments)...)
	if payload.MessageReference != nil {
		event.RefID = payload.MessageReference.MessageID
	}
	api.Receive(ctx, event)
}

// deliverOpen 规范化群聊与单聊消息。
func deliverOpen(ctx context.Context, api internal.API, client *Client, data json.RawMessage, group bool) {
	var payload openPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		slog.Warn("[QQ]Message Parse Failed", "err", err)
		return
	}
	if payload.ID == "" || payload.Author.ID == client.BotID() {
		return
	}
	roomID := roomC2C + firstNonEmpty(payload.UserOpenID, payload.Author.UserOpenID, payload.Author.ID)
	if group {
		roomID = roomGroup + firstNonEmpty(payload.GroupOpenID, payload.Author.MemberOpenID)
	}
	client.rememberMsg(roomID, payload.ID)
	event := &internal.Event{
		ID:       payload.ID,
		Type:     internal.TypeMessage,
		Time:     parseTime(payload.Timestamp),
		Platform: "qq",
		RoomID:   roomID,
		Sender: &internal.Sender{
			ID:   firstNonEmpty(payload.Author.ID, payload.Author.MemberOpenID, payload.Author.UserOpenID),
			Name: firstNonEmpty(payload.Author.ID, payload.Author.MemberOpenID, payload.Author.UserOpenID),
			Type: internal.SenderUser,
		},
	}
	event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: payload.Content})
	if text := strings.TrimSpace(event.Segments[0].Text); text == "" {
		event.Segments = event.Segments[:0]
	}
	event.Segments = append(event.Segments, attachmentSegments(payload.Attachments)...)
	api.Receive(ctx, event)
}

// deliverDelete 规范化消息撤回事件。
func deliverDelete(ctx context.Context, api internal.API, client *Client, data json.RawMessage, roomPrefix string) {
	var payload deletePayload
	if err := json.Unmarshal(data, &payload); err != nil {
		slog.Warn("[QQ]Revoke Parse Failed", "err", err)
		return
	}
	if payload.Message.ID == "" || client.isSent(payload.Message.ID) {
		return
	}
	api.Receive(ctx, &internal.Event{
		ID:       fmt.Sprintf("revoke_%s", payload.Message.ID),
		Type:     internal.TypeRevoke,
		Time:     time.Now(),
		Platform: "qq",
		RoomID:   roomPrefix + payload.Message.ChannelID,
		RefID:    payload.Message.ID,
	})
}

// deliverReaction 规范化频道回应事件。
func deliverReaction(ctx context.Context, api internal.API, client *Client, data json.RawMessage, removed bool) {
	var payload reactionPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		slog.Warn("[QQ]Reaction Parse Failed", "err", err)
		return
	}
	userID := payload.UserID
	if payload.UserInfo != nil && payload.UserInfo.ID != "" {
		userID = payload.UserInfo.ID
	}
	if userID == "" || userID == client.BotID() || payload.Emoji.ID == "" {
		return
	}
	refID := payload.Target.ID
	if payload.Target.MessageInfo != nil {
		refID = payload.Target.MessageInfo.MessageID
	}
	if refID == "" {
		return
	}
	extra := internal.Properties{}
	if removed {
		extra["remove"] = true
	}
	api.Receive(ctx, &internal.Event{
		ID:       fmt.Sprintf("reaction_%s_%s_%s_%t", refID, userID, payload.Emoji.ID, removed),
		Type:     internal.TypeReaction,
		Time:     time.Now(),
		Platform: "qq",
		RoomID:   roomGuild + payload.ChannelID,
		Sender:   &internal.Sender{ID: userID, Name: userID, Type: internal.SenderUser},
		RefID:    refID,
		Segments: []internal.Segment{{Type: internal.SegReaction, Text: payload.Emoji.ID, Extra: extra}},
	})
}

// deliverFriendManage 发出好友添加与移除通知。
func deliverFriendManage(ctx context.Context, api internal.API, client *Client, data json.RawMessage, eventType string) {
	var payload managePayload
	if err := json.Unmarshal(data, &payload); err != nil {
		slog.Warn("[QQ]Friend Event Parse Failed", "err", err)
		return
	}
	if payload.OpenID == "" {
		return
	}
	deliverManageNotice(api, roomC2C+payload.OpenID, eventType, payload.OpenID, friendManageText(eventType))
}

// deliverGroupManage 发出群机器人添加与移除通知。
func deliverGroupManage(ctx context.Context, api internal.API, client *Client, data json.RawMessage, eventType string) {
	var payload managePayload
	if err := json.Unmarshal(data, &payload); err != nil {
		slog.Warn("[QQ]Group Event Parse Failed", "err", err)
		return
	}
	if payload.GroupOpenID == "" {
		return
	}
	actor := payload.OpMemberOpenID
	if actor == "" {
		actor = payload.GroupOpenID
	}
	deliverManageNotice(api, roomGroup+payload.GroupOpenID, eventType, actor, groupManageText(eventType))
}

// deliverManageNotice 为管理变更提交合成的通知事件。
func deliverManageNotice(api internal.API, roomID, eventType, actorID, text string) {
	api.Receive(context.Background(), &internal.Event{
		ID:       fmt.Sprintf("%s_%s_%d", eventType, actorID, time.Now().UnixNano()),
		Type:     internal.TypeNotice,
		Time:     time.Now(),
		Platform: "qq",
		RoomID:   roomID,
		Sender:   &internal.Sender{ID: actorID, Name: actorID, Type: internal.SenderSystem},
		Segments: []internal.Segment{{Type: internal.SegText, Text: text}},
	})
}

// friendManageText 返回好友管理事件的通知文本。
func friendManageText(eventType string) string {
	if eventType == "FRIEND_ADD" {
		return "添加了机器人"
	}
	return "删除了机器人"
}

// groupManageText 返回群管理事件的通知文本。
func groupManageText(eventType string) string {
	if eventType == "GROUP_ADD_ROBOT" {
		return "将机器人加入群聊"
	}
	return "将机器人移出群聊"
}

// contentSegments 将频道消息文本拆分为文本与提及消息段。
func contentSegments(content string, mentions []eventUser) []internal.Segment {
	names := make(map[string]string, len(mentions))
	for _, user := range mentions {
		names[user.ID] = user.Username
	}
	var segments []internal.Segment
	last := 0
	for _, match := range mentionPattern.FindAllStringSubmatchIndex(content, -1) {
		if start := match[0]; start > last {
			segments = append(segments, internal.Segment{Type: internal.SegText, Text: content[last:start]})
		}
		id := content[match[2]:match[3]]
		segments = append(segments, internal.Segment{Type: internal.SegMention, ID: id, Text: names[id]})
		last = match[1]
	}
	if last < len(content) {
		segments = append(segments, internal.Segment{Type: internal.SegText, Text: content[last:]})
	}
	if len(segments) == 1 && segments[0].Type == internal.SegText && strings.TrimSpace(segments[0].Text) == "" {
		return nil
	}
	return segments
}

// attachmentSegments 将载荷附件转换为媒体消息段。
func attachmentSegments(attachments []eventAttachment) []internal.Segment {
	var segments []internal.Segment
	for _, att := range attachments {
		fileURL := normalizeURL(att.URL)
		if fileURL == "" {
			continue
		}
		name := att.Filename
		if name == "" {
			name = path.Base(strings.SplitN(fileURL, "?", 2)[0])
		}
		segments = append(segments, internal.Segment{
			Type: mediaTypeByName(att.ContentType, name),
			ID:   att.ID,
			File: &internal.FileInfo{
				ID:       att.ID,
				URL:      fileURL,
				Name:     name,
				MimeType: att.ContentType,
				Size:     att.Size,
				Width:    att.Width,
				Height:   att.Height,
			},
		})
	}
	return segments
}

// mediaTypeByName 根据内容类型与文件扩展名推断消息段类型。
func mediaTypeByName(contentType, name string) internal.SegmentType {
	switch {
	case strings.HasPrefix(contentType, "image/"):
		return internal.SegImage
	case strings.HasPrefix(contentType, "video/"):
		return internal.SegVideo
	case strings.HasPrefix(contentType, "audio/"):
		return internal.SegAudio
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp":
		return internal.SegImage
	case ".mp4", ".mov", ".avi", ".mkv", ".webm":
		return internal.SegVideo
	case ".silk", ".amr", ".mp3", ".m4a", ".wav", ".ogg", ".aac", ".flac":
		return internal.SegAudio
	}
	return internal.SegFile
}

// normalizeURL 补全平台返回的协议相对 URL。
func normalizeURL(value string) string {
	if strings.HasPrefix(value, "//") {
		return "https:" + value
	}
	return value
}

// senderType 将机器人标志映射为发送者类型。
func senderType(bot bool) internal.SenderType {
	if bot {
		return internal.SenderBot
	}
	return internal.SenderUser
}

// parseTime 宽容地解析平台时间戳字符串。
func parseTime(value string) time.Time {
	if value == "" {
		return time.Now()
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, value); err == nil {
			return t
		}
	}
	return time.Now()
}

// roomKind 返回房间 ID 的类型前缀。
func roomKind(roomID string) string {
	for _, prefix := range []string{roomGroup, roomC2C, roomGuild, roomDM} {
		if strings.HasPrefix(roomID, prefix) {
			return prefix
		}
	}
	return roomGuild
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
