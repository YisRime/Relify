package kook

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"Relify/internal"
)

// handleEvent 将网关负载规范化为消息、系统或回应事件。
func handleEvent(ctx context.Context, api internal.API, client *Client, data json.RawMessage) {
	if api == nil || client == nil || len(data) == 0 {
		return
	}
	var payload eventPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		slog.Warn("[KOOK]Event Parse Failed", "err", err)
		return
	}
	if payload.Type == 255 {
		handleSystemEvent(ctx, api, client, &payload, data)
		return
	}
	if payload.MsgID == "" || payload.TargetID == "" {
		return
	}
	author := payload.Extra.Author
	if author.ID == "" {
		author.ID = payload.AuthorID
	}
	if author.ID == client.BotID() {
		return
	}
	if author.Bot && client.cfg.IgnoreBots {
		return
	}
	event := &internal.Event{
		ID:       payload.MsgID,
		Type:     internal.TypeMessage,
		Time:     msTime(payload.MsgTimestamp),
		Platform: "kook",
		RoomID:   payload.TargetID,
		Extra: internal.Properties{
			"channel_type": payload.ChannelType,
			"kook_event":   data,
		},
	}
	if payload.ChannelType == "PERSON" {
		client.rememberDirect(payload.TargetID)
		event.Extra["direct"] = true
	}
	if name := firstNonEmpty(author.Nickname, author.Username, author.ID); name != "" {
		senderType := internal.SenderUser
		if author.Bot {
			senderType = internal.SenderBot
		}
		event.Sender = &internal.Sender{ID: author.ID, Name: name, Type: senderType, Avatar: author.Avatar}
	}
	if quote := payload.Extra.Quote; quote != nil {
		if refID := firstNonEmpty(quote.MessageID, quote.ID); refID != "" {
			event.RefID = refID
		}
	}
	mentionNames := map[string]string{}
	for _, part := range payload.Extra.KMarkdown.MentionPart {
		if part.ID != "" {
			mentionNames[part.ID] = firstNonEmpty(part.Nickname, part.Username, part.ID)
		}
	}
	content := payload.StringContent()
	switch payload.Type {
	case 1:
		event.Segments = append(event.Segments, parseKMarkdown(content, mentionNames)...)
	case 2, 3, 4, 8:
		segment := mediaSegment(payload.Type, content, payload.Extra.Attachments)
		if segment != nil {
			event.Segments = append(event.Segments, *segment)
		}
	case 9:
		event.Segments = append(event.Segments, parseKMarkdown(content, mentionNames)...)
		event.Extra["kmarkdown"] = payload.Extra.KMarkdown
	case 10:
		if text := extractCardText(content); text != "" {
			event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: text})
		} else {
			event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: "[卡片消息]"})
		}
		event.Extra["card"] = content
	default:
		event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: fmt.Sprintf("[KOOK 消息类型 %d]", payload.Type)})
	}
	if len(payload.Extra.Mention) > 0 {
		event.Extra["mentions"] = payload.Extra.Mention
	}
	if len(event.Segments) == 0 {
		return
	}
	if event.Sender == nil {
		event.Sender = &internal.Sender{ID: payload.AuthorID, Name: payload.AuthorID, Type: internal.SenderUser}
	}
	slog.Debug("[KOOK]Message Normalized", "msg_id", payload.MsgID, "type", payload.Type)
	api.Receive(ctx, event)
}

// handleSystemEvent 将类型 255 系统负载映射为回应、编辑、撤回和通知事件。
func handleSystemEvent(ctx context.Context, api internal.API, client *Client, payload *eventPayload, raw json.RawMessage) {
	body := payload.Extra.Body
	eventType := payload.Extra.SystemType
	roomID := firstNonEmpty(body.ChannelID, body.ID, payload.TargetID)

	switch eventType {
	case "added_reaction", "deleted_reaction":
		if body.UserID == client.BotID() || body.MsgID == "" {
			return
		}
		emoji := decodeEmoji(firstNonEmpty(body.Emoji.Name, body.Emoji.ID))
		if emoji == "" {
			return
		}
		event := &internal.Event{
			ID:       fmt.Sprintf("reaction_%s_%s", body.MsgID, payload.MsgID),
			Type:     internal.TypeReaction,
			Time:     msTime(payload.MsgTimestamp),
			Platform: "kook",
			RoomID:   roomID,
			RefID:    body.MsgID,
			Sender:   &internal.Sender{ID: body.UserID, Name: body.UserID, Type: internal.SenderUser},
			Segments: []internal.Segment{{Type: internal.SegReaction, Text: emoji}},
			Extra:    internal.Properties{"kook_event": raw},
		}
		if eventType == "deleted_reaction" {
			event.Segments[0].Extra = internal.Properties{"remove": true}
		}
		api.Receive(ctx, event)
	case "updated_message", "updated_direct_message":
		if body.MsgID == "" || client.isSent(body.MsgID) {
			return
		}
		event := &internal.Event{
			ID:       fmt.Sprintf("edit_%s_%s", body.MsgID, payload.MsgID),
			Type:     internal.TypeEdit,
			Time:     msTime(firstNonZero(body.UpdatedAt, payload.MsgTimestamp)),
			Platform: "kook",
			RoomID:   roomID,
			RefID:    body.MsgID,
			Extra:    internal.Properties{"kook_event": raw},
		}
		event.Segments = append(event.Segments, parseKMarkdown(body.Content, nil)...)
		if len(event.Segments) == 0 {
			return
		}
		api.Receive(ctx, event)
	case "deleted_message", "deleted_direct_message":
		if body.MsgID == "" || client.isSent(body.MsgID) {
			return
		}
		api.Receive(ctx, &internal.Event{
			ID:       fmt.Sprintf("delete_%s_%s", body.MsgID, payload.MsgID),
			Type:     internal.TypeRevoke,
			Time:     msTime(payload.MsgTimestamp),
			Platform: "kook",
			RoomID:   roomID,
			RefID:    body.MsgID,
			Sender:   &internal.Sender{ID: "kook", Name: "KOOK", Type: internal.SenderSystem},
			Extra:    internal.Properties{"kook_event": raw},
		})
	default:
		switch eventType {
		case "pinned_message", "unpinned_message", "joined_channel", "exited_channel":
		default:
			return
		}
		if roomID == "" {
			return
		}
		text, ok := systemNoticeText(eventType, body)
		if !ok {
			return
		}
		event := &internal.Event{
			ID:       fmt.Sprintf("notice_%s_%s", eventType, payload.MsgID),
			Type:     internal.TypeNotice,
			Time:     msTime(payload.MsgTimestamp),
			Platform: "kook",
			RoomID:   roomID,
			Sender:   &internal.Sender{ID: "kook", Name: "KOOK", Type: internal.SenderSystem},
			Segments: []internal.Segment{{Type: internal.SegText, Text: text}},
			Extra:    internal.Properties{"kook_event": raw, "kook_event_type": eventType},
		}
		if eventType == "pinned_message" || eventType == "unpinned_message" {
			event.RefID = body.MsgID
		}
		if userID := firstNonEmpty(body.UserID, body.OperatorID); userID != "" {
			event.Sender = &internal.Sender{ID: userID, Name: userID, Type: internal.SenderUser}
		}
		api.Receive(ctx, event)
	}
}

// kookNoticeLabels 将系统事件类型渲染为人类可读的通知文本。
var kookNoticeLabels = map[string]string{
	"added_channel":        "新增了频道",
	"updated_channel":      "更新了频道信息",
	"deleted_channel":      "删除了频道",
	"pinned_message":       "置顶了一条消息",
	"unpinned_message":     "取消了消息置顶",
	"joined_guild":         "加入了服务器",
	"exited_guild":         "退出了服务器",
	"updated_guild":        "服务器信息更新",
	"deleted_guild":        "服务器被删除",
	"joined_channel":       "进入了频道",
	"exited_channel":       "离开了频道",
	"guild_member_online":  "上线了",
	"guild_member_offline": "离线了",
	"updated_guild_member": "成员信息更新",
	"removed_member":       "被移出了服务器",
	"user_updated":         "用户信息更新",
	"self_joined_guild":    "机器人加入了服务器",
	"self_exited_guild":    "机器人退出了服务器",
	"added_emoji":          "新增了表情",
	"updated_emoji":        "更新了表情",
	"deleted_emoji":        "删除了表情",
	"added_role":           "新增了角色",
	"updated_role":         "更新了角色",
	"deleted_role":         "删除了角色",
	"joined_role":          "获得了角色",
	"exited_role":          "移除了角色",
	"updated_message":      "更新了消息",
	"deleted_message":      "删除了消息",
	"added_block":          "被拉黑了",
	"deleted_block":        "被取消拉黑",
	"deleted_group":        "群聊已被解散",
	"updated_group":        "群聊信息更新",
	"member_joined_group":  "加入了群聊",
	"member_removed_group": "退出了群聊",
	"card_data_click":      "点击了卡片按钮",
}

// systemNoticeText 渲染一个系统事件并附带可选详情。
func systemNoticeText(eventType string, body systemBody) (string, bool) {
	if eventType == "" {
		return "", false
	}
	label, ok := kookNoticeLabels[eventType]
	if !ok {
		return fmt.Sprintf("[KOOK] %s", eventType), true
	}
	detail := firstNonEmpty(body.Name, body.Content)
	if detail != "" {
		return label + ": " + detail, true
	}
	return label, true
}

// eventPayload 镜像 kook 网关事件负载的通用字段。
type eventPayload struct {
	// ChannelType 区分 GROUP、PERSON 等频道类型。
	ChannelType string `json:"channel_type"`
	// Type 是数字消息类型。
	Type int `json:"type"`
	// TargetID 是消息所属的频道或用户。
	TargetID string `json:"target_id"`
	// AuthorID 是作者用户 ID。
	AuthorID string `json:"author_id"`
	// Content 是消息内容，随类型为字符串或对象。
	Content any `json:"content"`
	// MsgID 是消息 ID。
	MsgID string `json:"msg_id"`
	// MsgTimestamp 是消息时间戳（毫秒）。
	MsgTimestamp int64 `json:"msg_timestamp"`
	// Nonce 是网关回显的客户端随机数。
	Nonce string `json:"nonce"`
	// Extra 携带所有事件类型共享的扩展负载。
	Extra eventExtra `json:"extra"`
}

// StringContent 将对象内容序列化为文本返回。
func (p *eventPayload) StringContent() string {
	switch value := p.Content.(type) {
	case string:
		return value
	case nil:
		return ""
	default:
		buf, err := json.Marshal(value)
		if err != nil {
			return ""
		}
		return string(buf)
	}
}

// eventExtra 描述普通事件和系统事件的 extra 对象。
type eventExtra struct {
	// SystemType 是 extra.type 为字符串时的系统事件类型名。
	SystemType string `json:"-"`
	// Body 是系统事件主体。
	Body systemBody `json:"body"`
	// GuildID 是服务器 ID。
	GuildID string `json:"guild_id"`
	// ChannelName 是频道名称。
	ChannelName string `json:"channel_name"`
	// Mention 列出被提及的用户 ID。
	Mention []string `json:"mention"`
	// MentionAll 表示是否 @所有人。
	MentionAll bool `json:"mention_all"`
	// MentionRoles 列出被提及的角色负载。
	MentionRoles []json.RawMessage `json:"mention_roles"`
	// MentionHere 表示是否 @在线成员。
	MentionHere bool `json:"mention_here"`
	// Author 是消息作者。
	Author UserInfo `json:"author"`
	// Attachments 是媒体消息的附件。
	Attachments attachment `json:"attachments"`
	// Quote 在存在时描述被引用的消息。
	Quote *quoteInfo `json:"quote"`
	// KMarkdown 在存在时描述 kmarkdown 负载。
	KMarkdown kmarkdownInfo `json:"kmarkdown"`
}

// UnmarshalJSON 解码 extra 并兼容字符串与数字类型的 type 字段。
func (e *eventExtra) UnmarshalJSON(data []byte) error {
	type alias eventExtra
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var rawType struct {
		Type json.RawMessage `json:"type"`
	}
	if err := json.Unmarshal(data, &rawType); err == nil && len(rawType.Type) > 0 {
		var text string
		if err := json.Unmarshal(rawType.Type, &text); err == nil {
			decoded.SystemType = text
		}
	}
	*e = eventExtra(decoded)
	return nil
}

// systemBody 收集系统事件主体的通用字段。
type systemBody struct {
	// MsgID 是受影响的消息 ID。
	MsgID string `json:"msg_id"`
	// ID 是受影响对象的 ID。
	ID string `json:"id"`
	// ChannelID 是受影响的频道 ID。
	ChannelID string `json:"channel_id"`
	// UserID 是操作用户 ID。
	UserID string `json:"user_id"`
	// TargetUserID 是目标用户 ID。
	TargetUserID string `json:"target_user_id"`
	// OperatorID 是操作者 ID。
	OperatorID string `json:"operator_id"`
	// Content 是通知内容。
	Content string `json:"content"`
	// UpdatedAt 是更新时间（秒）。
	UpdatedAt int64 `json:"updated_at"`
	// Name 是受影响对象的名称。
	Name string `json:"name"`
	// Emoji 是回应的表情描述。
	Emoji emojiInfo `json:"emoji"`
}

// attachment 描述一个媒体附件。
type attachment struct {
	// Type 是附件媒体类型。
	Type string `json:"type"`
	// URL 是下载地址。
	URL string `json:"url"`
	// Name 是文件名。
	Name string `json:"name"`
	// FileType 是文件格式标记。
	FileType string `json:"file_type"`
	// Size 是文件大小（字节）。
	Size int64 `json:"size"`
	// Duration 是音频或视频时长（秒）。
	Duration float64 `json:"duration"`
	// Width 是媒体宽度（像素）。
	Width int `json:"width"`
	// Height 是媒体高度（像素）。
	Height int `json:"height"`
}

// quoteInfo 描述一条被引用的消息。
type quoteInfo struct {
	// ID 是引用对象 ID。
	ID string `json:"id"`
	// MessageID 是被引用的消息 ID。
	MessageID string `json:"message_id"`
	// Content 是被引用的文本。
	Content string `json:"content"`
}

// kmarkdownInfo 描述一个 kmarkdown 负载。
type kmarkdownInfo struct {
	// RawContent 是原始 kmarkdown 文本。
	RawContent string `json:"raw_content"`
	// MentionPart 列出文本中嵌入的提及描述。
	MentionPart []mentionUser `json:"mention_part"`
}

// mentionUser 描述一个 kmarkdown 提及。
type mentionUser struct {
	// ID 是被提及的用户 ID。
	ID string `json:"id"`
	// Username 是用户名。
	Username string `json:"username"`
	// Nickname 是昵称。
	Nickname string `json:"nickname"`
	// FullName 是完整显示名。
	FullName string `json:"full_name"`
	// Avatar 是头像地址。
	Avatar string `json:"avatar"`
}

// emojiInfo 描述一个回应表情。
type emojiInfo struct {
	// ID 是自定义表情 ID。
	ID string `json:"id"`
	// Name 是表情名称或代码。
	Name string `json:"name"`
}

// mentionPattern 匹配形如 (met)id(met) 的 kmarkdown 提及标记。
var mentionPattern = regexp.MustCompile(`\(met\)([^)]*?)\(met\)`)

// parseKMarkdown 将 kmarkdown 文本拆分为文本与提及分段。
func parseKMarkdown(content string, mentionNames map[string]string) []internal.Segment {
	if content == "" {
		return nil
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
		name := mentionNames[id]
		switch {
		case id == "all":
			name = firstNonEmpty(name, "@全体成员")
		case id == "here":
			name = firstNonEmpty(name, "@在线成员")
		default:
			name = firstNonEmpty(name, "@"+id)
		}
		segments = append(segments, internal.Segment{Type: internal.SegMention, ID: id, Text: name})
		position = end
	}
	if position < len(content) {
		segments = append(segments, internal.Segment{Type: internal.SegText, Text: content[position:]})
	}
	return segments
}

// mediaSegment 根据负载附件构建媒体分段。
func mediaSegment(messageType int, content string, att attachment) *internal.Segment {
	info := &internal.FileInfo{
		URL:      firstNonEmpty(att.URL, content),
		Name:     att.Name,
		MimeType: att.FileType,
		Size:     att.Size,
		Width:    att.Width,
		Height:   att.Height,
		Duration: int(att.Duration),
	}
	switch messageType {
	case 2:
		return &internal.Segment{Type: internal.SegImage, File: info}
	case 3:
		return &internal.Segment{Type: internal.SegVideo, File: info}
	case 8:
		return &internal.Segment{Type: internal.SegAudio, File: info}
	default:
		return &internal.Segment{Type: internal.SegFile, File: info}
	}
}

// decodeEmoji 将 kook 表情码形式转换为 unicode 字符。
func decodeEmoji(emoji string) string {
	emoji = strings.TrimSpace(emoji)
	if emoji == "" {
		return ""
	}
	if strings.HasPrefix(emoji, "[#") && strings.HasSuffix(emoji, ";]") {
		if code, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(emoji, "[#"), ";]"), 10, 32); err == nil {
			return string(rune(code))
		}
	}
	return emoji
}

// extractCardText 从卡片消息负载中提取纯文本。
func extractCardText(content string) string {
	var root any
	if err := json.Unmarshal([]byte(content), &root); err != nil {
		return ""
	}
	var builder strings.Builder
	collectCardText(root, &builder)
	return strings.TrimSpace(builder.String())
}

// collectCardText 遍历卡片元素并收集可读文本。
func collectCardText(node any, builder *strings.Builder) {
	switch value := node.(type) {
	case []any:
		for _, item := range value {
			collectCardText(item, builder)
		}
	case map[string]any:
		elementType, _ := value["type"].(string)
		text, _ := value["content"].(string)
		switch elementType {
		case "plain-text", "kmarkdown", "paragraph":
			if text != "" {
				builder.WriteString(text)
				builder.WriteByte('\n')
			}
			return
		case "image", "button":
			return
		}
		for _, child := range value {
			collectCardText(child, builder)
		}
	}
}

// msTime 转换毫秒时间戳，无效值回退为当前时间。
func msTime(ms int64) time.Time {
	if ms <= 0 {
		return time.Now()
	}
	return time.UnixMilli(ms)
}

// firstNonZero 返回第一个非零整数，否则返回零。
func firstNonZero(values ...int64) int64 {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}
