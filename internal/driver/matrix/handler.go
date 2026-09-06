package matrix

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"Relify/internal"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// cachedReaction 缓存表情回应事件，以便其撤销可以被转换为移除操作。
type cachedReaction struct {
	// target 是该表情回应所指向的事件 ID。
	target string
	// key 是表情回应的 emoji 键。
	key string
	// sender 是表情回应发送者的快照。
	sender internal.Sender
}

// processEventContext 将一个 matrix 事件转换为规范化事件并提交。
func (m *Matrix) processEventContext(ctx context.Context, evt *event.Event) {
	if evt == nil {
		return
	}

	if evt.Sender == m.botUserID || strings.HasPrefix(evt.Sender.String(), "@"+m.cfg.AppService.Namespace) {
		return
	}

	e := &internal.Event{
		Platform: "matrix",
		Time:     time.UnixMilli(evt.Timestamp),
		RoomID:   evt.RoomID.String(),
		Extra:    internal.Properties{"event_type": evt.Type.Type},
	}
	e.Extra["matrix_content"] = matrixContent(evt.Content)
	if evt.StateKey != nil {
		e.Extra["state_key"] = *evt.StateKey
	}
	if evt.Redacts != "" {
		e.Extra["redacts"] = evt.Redacts.String()
	}
	parseEventContent(evt)

	switch evt.Type {
	case event.EventMessage:
		m.handleMessage(ctx, evt, e)
	case event.EventReaction:
		m.handleReaction(ctx, evt, e)
	case event.EventRedaction:
		m.handleRedaction(ctx, evt, e)
	case event.EventSticker:
		m.handleSticker(ctx, evt, e)
	case event.StateMember:
		m.handleMember(ctx, evt, e)
	case event.StateRoomName:
		m.handleRoomName(ctx, evt, e)
	case event.StateTopic:
		m.handleRoomTopic(ctx, evt, e)
	case event.StateRoomAvatar:
		m.handleRoomAvatar(ctx, evt, e)
	case event.EventEncrypted:
		e.ID = evt.ID.String()
		e.Type = internal.TypeNotice
		e.Sender = m.buildSender(ctx, evt.Sender, evt.RoomID)
		e.Segments = []internal.Segment{{Type: internal.SegText, Text: "[Matrix 加密消息]"}}
	default:
		m.handleUnknown(ctx, evt, e)
	}

	if e.Type != "" && m.api != nil {
		m.api.Receive(ctx, e)
	}
}

// parseEventContent 确保 SDK 已从原始形式解析出事件内容。
func parseEventContent(evt *event.Event) {
	if evt.Content.Parsed != nil {
		return
	}
	if len(evt.Content.VeryRaw) == 0 && evt.Content.Raw != nil {
		if data, err := json.Marshal(evt.Content.Raw); err == nil {
			evt.Content.VeryRaw = data
		}
	}
	if len(evt.Content.VeryRaw) > 0 {
		_ = evt.Content.ParseRaw(evt.Type)
	}
}

// matrixContent 将事件内容序列化回原始属性映射。
func matrixContent(content event.Content) internal.Properties {
	data, err := json.Marshal(&content)
	if err != nil {
		return internal.Properties{}
	}
	var raw internal.Properties
	if err = json.Unmarshal(data, &raw); err != nil {
		return internal.Properties{}
	}
	return raw
}

// handleReaction 将表情回应事件映射为 reaction 事件。
func (m *Matrix) handleReaction(ctx context.Context, src *event.Event, dst *internal.Event) {
	content := src.Content.AsReaction()
	if content == nil || content.RelatesTo.EventID == "" || content.RelatesTo.Key == "" {
		return
	}
	dst.Type = internal.TypeReaction
	dst.ID = src.ID.String()
	dst.Sender = m.buildSender(ctx, src.Sender, src.RoomID)
	dst.RefID = content.RelatesTo.EventID.String()
	dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegReaction, ID: src.ID.String(), Text: content.RelatesTo.Key})
	m.cache.Store("reaction_"+src.ID.String(), cachedReaction{target: dst.RefID, key: content.RelatesTo.Key, sender: *dst.Sender})
}

// handleMessage 将消息事件映射为 message、edit 或 reply 事件。
func (m *Matrix) handleMessage(ctx context.Context, src *event.Event, dst *internal.Event) {
	content := src.Content.AsMessage()
	if content == nil {
		return
	}
	dst.ID = src.ID.String()
	dst.Type = internal.TypeMessage
	dst.Sender = m.buildSender(ctx, src.Sender, src.RoomID)

	if content.RelatesTo != nil && content.RelatesTo.Type == event.RelReplace {
		dst.Type = internal.TypeEdit
		dst.RefID = content.RelatesTo.EventID.String()
		if content.NewContent != nil {
			content = content.NewContent
		}
	} else if content.RelatesTo != nil && content.RelatesTo.InReplyTo != nil {
		dst.RefID = content.RelatesTo.InReplyTo.EventID.String()
	}

	switch content.MsgType {
	case event.MsgText, event.MsgNotice, event.MsgEmote:
		body := content.Body
		if content.MsgType == event.MsgEmote {
			body = "* " + body
		}

		body = stripFallback(body)
		dst.Segments = append(dst.Segments, internal.Segment{
			Type: internal.SegText,
			Text: body,
		})

	case event.MsgImage, event.MsgVideo, event.MsgAudio, event.MsgFile:
		if content.File != nil {
			dst.Segments = append(dst.Segments, internal.Segment{
				Type: internal.SegText,
				Text: fmt.Sprintf("[Matrix 加密附件] %s", content.GetFileName()),
				Extra: internal.Properties{
					"encrypted":   true,
					"matrix_file": matrixValue(content.File),
				},
			})
			return
		}
		if content.URL == "" {
			dst.Segments = append(dst.Segments, internal.Segment{
				Type:  internal.SegText,
				Text:  fmt.Sprintf("[Matrix 媒体附件不可用] %s", content.GetFileName()),
				Extra: internal.Properties{"matrix_msgtype": string(content.MsgType)},
			})
			return
		}
		fileInfo := &internal.FileInfo{
			URL:  m.mxcToURL(string(content.URL)),
			Name: content.Body,
		}
		if content.Info != nil {
			fileInfo.Size = int64(content.Info.Size)
			fileInfo.MimeType = content.Info.MimeType
			fileInfo.Width = content.Info.Width
			fileInfo.Height = content.Info.Height
			fileInfo.Duration = content.Info.Duration / 1000
		}
		if content.FileName != "" {
			fileInfo.Name = content.FileName
		}

		segType := internal.SegFile
		switch content.MsgType {
		case event.MsgImage:
			segType = internal.SegImage
		case event.MsgVideo:
			segType = internal.SegVideo
		case event.MsgAudio:
			segType = internal.SegAudio
		}

		dst.Segments = append(dst.Segments, internal.Segment{
			Type: segType,
			File: fileInfo,
		})
	case event.MsgLocation:
		dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: fmt.Sprintf("[位置] %s %s", content.Body, content.GeoURI)})
	default:
		if content.Body != "" {
			dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: content.Body})
		} else {
			dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: fmt.Sprintf("[Matrix 消息类型 %s]", content.MsgType)})
		}
	}
}

// handleSticker 将贴纸事件映射为图片或文本事件。
func (m *Matrix) handleSticker(ctx context.Context, src *event.Event, dst *internal.Event) {
	content := src.Content.AsMessage()
	if content == nil {
		return
	}
	dst.ID, dst.Type, dst.Sender = src.ID.String(), internal.TypeMessage, m.buildSender(ctx, src.Sender, src.RoomID)
	if content.File != nil {
		dst.Segments = []internal.Segment{{
			Type:  internal.SegText,
			Text:  fmt.Sprintf("[Matrix 加密贴纸] %s", content.GetFileName()),
			Extra: internal.Properties{"encrypted": true, "matrix_file": matrixValue(content.File), "sticker": true},
		}}
		return
	}
	if content.URL == "" {
		dst.Segments = []internal.Segment{{
			Type:  internal.SegText,
			Text:  fmt.Sprintf("[Matrix 贴纸不可用] %s", content.GetFileName()),
			Extra: internal.Properties{"sticker": true},
		}}
		return
	}
	file := &internal.FileInfo{URL: m.mxcToURL(string(content.URL)), Name: content.Body}
	if content.Info != nil {
		file.Size = int64(content.Info.Size)
		file.MimeType = content.Info.MimeType
		file.Width = content.Info.Width
		file.Height = content.Info.Height
	}
	dst.Segments = []internal.Segment{{Type: internal.SegImage, File: file, Extra: internal.Properties{"sticker": true}}}
}

// handleRoomName 在房间名称变更时发出通知。
func (m *Matrix) handleRoomName(ctx context.Context, src *event.Event, dst *internal.Event) {
	content := src.Content.AsRoomName()
	if content == nil {
		return
	}
	text := "Matrix 房间名称已清除"
	if content.Name != "" {
		text = fmt.Sprintf("Matrix 房间名称变更为 %s", content.Name)
	}
	m.setNotice(ctx, src, dst, text)
	dst.Extra["room_name"] = content.Name
}

// handleRoomTopic 在房间主题变更时发出通知。
func (m *Matrix) handleRoomTopic(ctx context.Context, src *event.Event, dst *internal.Event) {
	content := src.Content.AsTopic()
	if content == nil {
		return
	}
	text := "Matrix 房间主题已清除"
	if content.Topic != "" {
		text = fmt.Sprintf("Matrix 房间主题变更为 %s", content.Topic)
	}
	m.setNotice(ctx, src, dst, text)
	dst.Extra["room_topic"] = content.Topic
}

// handleRoomAvatar 在房间头像变更时发出通知。
func (m *Matrix) handleRoomAvatar(ctx context.Context, src *event.Event, dst *internal.Event) {
	content := src.Content.AsRoomAvatar()
	if content == nil {
		return
	}
	text := "Matrix 房间头像已清除"
	if content.MSC3414File != nil {
		text = "Matrix 房间头像已更新（加密附件）"
		dst.Extra["encrypted_avatar"] = matrixValue(content.MSC3414File)
	} else if content.URL != "" {
		text = "Matrix 房间头像已更新"
		dst.Extra["room_avatar"] = m.mxcToURL(string(content.URL))
	}
	m.setNotice(ctx, src, dst, text)
}

// handleUnknown 对不支持的房间事件发出通用通知。
func (m *Matrix) handleUnknown(ctx context.Context, src *event.Event, dst *internal.Event) {
	if src.RoomID == "" {
		return
	}
	m.setNotice(ctx, src, dst, fmt.Sprintf("[Matrix 事件 %s]", src.Type.Type))
}

// setNotice 将事件填充为由 matrix 发送者发出的文本通知。
func (m *Matrix) setNotice(ctx context.Context, src *event.Event, dst *internal.Event, text string) {
	dst.ID = src.ID.String()
	dst.Type = internal.TypeNotice
	dst.Sender = m.buildSender(ctx, src.Sender, src.RoomID)
	dst.Segments = []internal.Segment{{Type: internal.SegText, Text: text}}
}

// matrixValue 将值经 JSON 往返转换为普通表示。
func matrixValue(value any) any {
	data, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var result any
	if err = json.Unmarshal(data, &result); err != nil {
		return nil
	}
	return result
}

// handleMember 在成员变动时发出描述性通知。
func (m *Matrix) handleMember(ctx context.Context, src *event.Event, dst *internal.Event) {
	content := src.Content.AsMember()
	if content == nil {
		return
	}
	dst.ID, dst.Type, dst.Sender = src.ID.String(), internal.TypeNotice, m.buildSender(ctx, src.Sender, src.RoomID)
	target := "成员"
	if src.StateKey != nil && *src.StateKey != "" {
		target = *src.StateKey
	}
	dst.Segments = []internal.Segment{{Type: internal.SegText, Text: fmt.Sprintf("%s 状态变更为 %s", target, content.Membership)}}
	dst.Extra["membership"] = string(content.Membership)
}

// handleRedaction 将撤销事件映射为表情回应移除或 revoke 事件。
func (m *Matrix) handleRedaction(ctx context.Context, src *event.Event, dst *internal.Event) {
	redactedID := src.Redacts.String()
	if reaction, ok := m.loadReaction(ctx, src.RoomID, id.EventID(redactedID)); ok {
		sender := reaction.sender
		dst.Type = internal.TypeReaction
		dst.ID = src.ID.String()
		dst.RefID = reaction.target
		dst.Sender = &sender
		dst.Segments = []internal.Segment{{
			Type:  internal.SegReaction,
			ID:    redactedID,
			Text:  reaction.key,
			Extra: internal.Properties{"remove": true},
		}}
		return
	}
	dst.Type = internal.TypeRevoke
	dst.ID = src.ID.String()
	dst.RefID = redactedID
	dst.Sender = m.buildSender(ctx, src.Sender, src.RoomID)
}

// loadReaction 解析撤销事件背后缓存或拉取的表情回应。
func (m *Matrix) loadReaction(ctx context.Context, roomID id.RoomID, eventID id.EventID) (cachedReaction, bool) {
	if cached, ok := m.cache.LoadAndDelete("reaction_" + eventID.String()); ok {
		return cached.(cachedReaction), true
	}
	if m.as == nil {
		return cachedReaction{}, false
	}
	source, err := m.as.BotIntent().GetEvent(ctx, roomID, eventID)
	if err != nil || source == nil || source.Type != event.EventReaction {
		return cachedReaction{}, false
	}
	if source.Content.Parsed == nil {
		if err := source.Content.ParseRaw(source.Type); err != nil {
			return cachedReaction{}, false
		}
	}
	content := source.Content.AsReaction()
	if content == nil || content.RelatesTo.EventID == "" || content.RelatesTo.Key == "" {
		return cachedReaction{}, false
	}
	sender := m.buildSender(ctx, source.Sender, roomID)
	return cachedReaction{
		target: content.RelatesTo.EventID.String(),
		key:    content.RelatesTo.Key,
		sender: *sender,
	}, true
}

// buildSender 使用缓存的成员名称和头像构建发送者。
func (m *Matrix) buildSender(ctx context.Context, userID id.UserID, roomID id.RoomID) *internal.Sender {
	sender := &internal.Sender{
		ID:   userID.String(),
		Type: internal.SenderUser,
	}

	key := "member_" + userID.String()
	if val, ok := m.cache.Load(key); ok {
		info := val.(map[string]string)
		sender.Name = info["name"]
		sender.Avatar = info["avatar"]
		return sender
	}

	if m.as == nil {
		sender.Name = userID.String()
		return sender
	}
	member := m.as.BotIntent().Member(ctx, roomID, userID)
	if member != nil {
		sender.Name = member.Displayname
		if sender.Name == "" {
			sender.Name = userID.String()
		}
		sender.Avatar = m.mxcToURL(string(member.AvatarURL))

		m.cache.Store(key, map[string]string{
			"name":   sender.Name,
			"avatar": sender.Avatar,
		})
	} else {
		sender.Name = userID.String()
	}

	return sender
}

// stripFallback 移除回复正文中的引用回退前缀。
func stripFallback(s string) string {
	if len(s) > 0 && s[0] == '>' {
		parts := strings.SplitN(s, "\n\n", 2)
		if len(parts) > 1 {
			return parts[1]
		}
	}
	return s
}
