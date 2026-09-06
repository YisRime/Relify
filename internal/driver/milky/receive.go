package milky

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"Relify/internal"
)

const (
	// sceneFriend 标记私聊好友场景。
	sceneFriend = "friend"
	// sceneGroup 标记群聊场景。
	sceneGroup = "group"
	// sceneTemp 标记临时会话场景。
	sceneTemp = "temp"
)

// eventEnvelope 是 milky 事件的外层包装。
type eventEnvelope struct {
	// Time 是事件的 Unix 时间戳。
	Time int64 `json:"time"`
	// SelfID 是机器人账号 ID。
	SelfID int64 `json:"self_id"`
	// EventType 是事件类型名称。
	EventType string `json:"event_type"`
	// Data 是事件负载。
	Data json.RawMessage `json:"data"`
}

// incomingMessage 是 message_receive 事件的负载。
type incomingMessage struct {
	// MessageScene 是消息的会话场景。
	MessageScene string `json:"message_scene"`
	// PeerID 是会话的群或用户 ID。
	PeerID int64 `json:"peer_id"`
	// MessageSeq 是消息序列号。
	MessageSeq int64 `json:"message_seq"`
	// SenderID 是发送者账号 ID。
	SenderID int64 `json:"sender_id"`
	// Time 是发送时间戳（秒）。
	Time int64 `json:"time"`
	// Segments 列出消息段。
	Segments []incomingSegment `json:"segments"`
	// Friend 描述好友聊天时的对端。
	Friend *friendEntity `json:"friend"`
	// Group 描述对端群。
	Group *groupEntity `json:"group"`
	// GroupMember 描述作为群成员的发送者。
	GroupMember *groupMember `json:"group_member"`
}

// incomingSegment 是一个原始消息段。
type incomingSegment struct {
	// Type 是消息段类型名称。
	Type string `json:"type"`
	// Data 是消息段负载。
	Data internal.Properties `json:"data"`
}

// friendEntity 描述好友对端。
type friendEntity struct {
	// UserID 是好友用户 ID。
	UserID int64 `json:"user_id"`
	// Nickname 是昵称。
	Nickname string `json:"nickname"`
	// Remark 是好友备注。
	Remark string `json:"remark"`
}

// groupEntity 描述群对端。
type groupEntity struct {
	// GroupID 是群 ID。
	GroupID int64 `json:"group_id"`
	// GroupName 是群名称。
	GroupName string `json:"group_name"`
	// Description 是群描述。
	Description string `json:"description"`
}

// groupMember 描述作为群成员的发送者。
type groupMember struct {
	// UserID 是成员用户 ID。
	UserID int64 `json:"user_id"`
	// Nickname 是成员昵称。
	Nickname string `json:"nickname"`
	// Card 是成员群名片。
	Card string `json:"card"`
	// Title 是成员头衔。
	Title string `json:"title"`
	// Role 是成员角色名称。
	Role string `json:"role"`
}

// handleEvent 将原始事件负载规范化后提交给核心。
func handleEvent(ctx context.Context, api internal.API, client *Client, data []byte) {
	if api == nil {
		return
	}
	var envelope eventEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.EventType == "" {
		slog.Warn("[Milky]Event Parse Failed", "err", err)
		return
	}
	var event *internal.Event
	if envelope.EventType == "message_receive" {
		event = normalizeMessage(ctx, client, &envelope, data)
	} else {
		event = normalizeNotice(ctx, client, &envelope, data)
	}
	if event == nil || event.RoomID == "" {
		slog.Debug("[Milky]Event Ignored", "event_type", envelope.EventType)
		return
	}
	api.Receive(ctx, event)
}

// normalizeMessage 将 message_receive 负载转换为消息事件。
func normalizeMessage(ctx context.Context, client *Client, envelope *eventEnvelope, raw []byte) *internal.Event {
	var message incomingMessage
	if json.Unmarshal(envelope.Data, &message) != nil || message.MessageScene == "" || message.PeerID == 0 {
		return nil
	}
	if message.SenderID == envelope.SelfID && consumesSentFile(client, message.Segments) {
		return nil
	}
	eventTime := message.Time
	if eventTime == 0 {
		eventTime = envelope.Time
	}
	event := &internal.Event{
		ID:       milkyMessageID(message.MessageScene, message.PeerID, message.MessageSeq),
		Type:     internal.TypeMessage,
		Time:     unixTime(eventTime),
		Platform: "milky",
		RoomID:   milkyRoomID(message.MessageScene, message.PeerID),
		Sender:   messageSender(&message, envelope.SelfID),
		Extra:    eventProperties(raw, envelope.Data),
	}
	event.Extra["message_scene"] = message.MessageScene
	event.Extra["self_id"] = envelope.SelfID
	for _, segment := range message.Segments {
		appendIncomingSegment(ctx, client, event, &message, envelope.SelfID, segment)
	}
	return event
}

// normalizeNotice 将非消息负载转换为通知、撤回或表情回应事件。
func normalizeNotice(ctx context.Context, client *Client, envelope *eventEnvelope, raw []byte) *internal.Event {
	data := internal.Properties{}
	if json.Unmarshal(envelope.Data, &data) != nil {
		return nil
	}
	event := &internal.Event{
		ID:       noticeEventID(envelope),
		Type:     internal.TypeNotice,
		Time:     unixTime(envelope.Time),
		Platform: "milky",
		RoomID:   noticeRoomID(envelope.EventType, data, envelope.SelfID),
		Sender:   noticeSender(envelope.EventType, data, envelope.SelfID),
		Extra:    eventProperties(raw, envelope.Data),
	}
	switch envelope.EventType {
	case "message_recall":
		scene := stringValue(data["message_scene"])
		peerID := int64Value(data["peer_id"])
		messageSeq := int64Value(data["message_seq"])
		event.Type = internal.TypeRevoke
		event.RefID = milkyMessageID(scene, peerID, messageSeq)
	case "group_message_reaction":
		groupID := int64Value(data["group_id"])
		messageSeq := int64Value(data["message_seq"])
		userID := int64Value(data["user_id"])
		faceID := stringValue(data["face_id"])
		reactionType := firstNonEmpty(stringValue(data["reaction_type"]), "face")
		event.Type = internal.TypeReaction
		event.RefID = milkyMessageID(sceneGroup, groupID, messageSeq)
		event.Segments = []internal.Segment{{
			Type: internal.SegReaction,
			ID:   fmt.Sprintf("milky-reaction:%d:%d:%d:%s:%s", groupID, messageSeq, userID, reactionType, faceID),
			Text: faceID,
			Extra: internal.Properties{
				"remove":        !boolValue(data["is_add"]),
				"reaction_type": reactionType,
			},
		}}
	case "friend_file_upload", "group_file_upload":
		if client != nil && client.consumeSentFile(stringValue(data["file_id"])) {
			return nil
		}
		event.Type = internal.TypeMessage
		file := &internal.FileInfo{
			ID:   stringValue(data["file_id"]),
			Name: stringValue(data["file_name"]),
			Size: int64Value(data["file_size"]),
		}
		file.URL = resolveUploadedFile(ctx, client, envelope.EventType, data, envelope.SelfID, file.ID)
		event.Segments = []internal.Segment{{Type: internal.SegFile, File: file}}
	default:
		description := noticeDescription(envelope.EventType, data)
		if description == "" {
			description = "[Milky 事件] " + envelope.EventType
		}
		event.Segments = []internal.Segment{{Type: internal.SegText, Text: description}}
	}
	return event
}

// consumesSentFile 报告自身发送的消息段是否回显了本机器人上传的文件。
func consumesSentFile(client *Client, segments []incomingSegment) bool {
	if client == nil {
		return false
	}
	for _, segment := range segments {
		if segment.Type == "file" && client.consumeSentFile(stringValue(segment.Data["file_id"])) {
			return true
		}
	}
	return false
}

// messageSender 构造带角色信息的消息事件发送者。
func messageSender(message *incomingMessage, selfID int64) *internal.Sender {
	name := strconv.FormatInt(message.SenderID, 10)
	role := internal.Properties{}
	if message.GroupMember != nil {
		name = firstNonEmpty(message.GroupMember.Card, message.GroupMember.Nickname, name)
		role["group_role"] = message.GroupMember.Role
		role["title"] = message.GroupMember.Title
	} else if message.Friend != nil {
		name = firstNonEmpty(message.Friend.Remark, message.Friend.Nickname, name)
	}
	senderType := internal.SenderUser
	if message.SenderID == selfID {
		senderType = internal.SenderBot
	}
	return &internal.Sender{
		ID:     strconv.FormatInt(message.SenderID, 10),
		Name:   name,
		Type:   senderType,
		Avatar: qqAvatar(message.SenderID),
		Role:   role,
	}
}

// noticeSender 推导通知事件的实施者。
func noticeSender(eventType string, data internal.Properties, selfID int64) *internal.Sender {
	userID := firstNonZero(
		int64Value(data["operator_id"]),
		int64Value(data["sender_id"]),
		int64Value(data["initiator_id"]),
		int64Value(data["user_id"]),
		selfID,
	)
	senderType := internal.SenderUser
	if userID == selfID || eventType == "bot_offline" {
		senderType = internal.SenderSystem
	}
	id := strconv.FormatInt(userID, 10)
	return &internal.Sender{ID: id, Name: id, Type: senderType, Avatar: qqAvatar(userID)}
}

// appendIncomingSegment 将一个原始消息段转换为规范化消息段。
func appendIncomingSegment(ctx context.Context, client *Client, event *internal.Event, message *incomingMessage, selfID int64, source incomingSegment) {
	extra := internal.Properties{"milky_type": source.Type, "milky_data": source.Data}
	segment := internal.Segment{Extra: extra}
	switch source.Type {
	case "text":
		segment.Type = internal.SegText
		segment.Text = stringValue(source.Data["text"])
	case "mention":
		segment.Type = internal.SegMention
		segment.ID = stringValue(source.Data["user_id"])
		segment.Text = firstNonEmpty(stringValue(source.Data["name"]), "@"+segment.ID)
	case "mention_all":
		segment.Type = internal.SegMention
		segment.ID = "all"
		segment.Text = "@全体成员"
	case "reply":
		event.RefID = milkyMessageID(message.MessageScene, message.PeerID, int64Value(source.Data["message_seq"]))
		return
	case "image":
		segment.Type = internal.SegImage
		segment.Text = stringValue(source.Data["summary"])
		segment.File = &internal.FileInfo{
			ID:     stringValue(source.Data["resource_id"]),
			URL:    stringValue(source.Data["temp_url"]),
			Width:  intValue(source.Data["width"]),
			Height: intValue(source.Data["height"]),
		}
	case "record":
		segment.Type = internal.SegAudio
		segment.File = &internal.FileInfo{
			ID:       stringValue(source.Data["resource_id"]),
			URL:      stringValue(source.Data["temp_url"]),
			Duration: intValue(source.Data["duration"]),
		}
	case "video":
		segment.Type = internal.SegVideo
		segment.File = &internal.FileInfo{
			ID:       stringValue(source.Data["resource_id"]),
			URL:      stringValue(source.Data["temp_url"]),
			Width:    intValue(source.Data["width"]),
			Height:   intValue(source.Data["height"]),
			Duration: intValue(source.Data["duration"]),
		}
	case "file":
		segment.Type = internal.SegFile
		segment.File = &internal.FileInfo{
			ID:   stringValue(source.Data["file_id"]),
			Name: stringValue(source.Data["file_name"]),
			Size: int64Value(source.Data["file_size"]),
		}
		segment.File.URL = resolveMessageFile(ctx, client, message, selfID, source.Data)
	case "market_face":
		segment.Type = internal.SegImage
		segment.Text = stringValue(source.Data["summary"])
		segment.File = &internal.FileInfo{ID: stringValue(source.Data["emoji_id"]), URL: stringValue(source.Data["url"])}
	case "face":
		segment.Type = internal.SegText
		segment.Text = fmt.Sprintf("[表情:%s]", stringValue(source.Data["face_id"]))
	case "markdown":
		segment.Type = internal.SegText
		segment.Text = stringValue(source.Data["content"])
	case "forward":
		segment.Type = internal.SegText
		segment.Text = firstNonEmpty(stringValue(source.Data["summary"]), stringValue(source.Data["title"]), "[合并转发]")
	case "light_app":
		segment.Type = internal.SegText
		segment.Text = firstNonEmpty(stringValue(source.Data["app_name"]), "[小程序]")
	case "xml":
		segment.Type = internal.SegText
		segment.Text = "[XML 消息]"
	default:
		segment.Type = internal.SegText
		segment.Text = "[Milky 消息段] " + source.Type
	}
	if segment.Type != "" {
		event.Segments = append(event.Segments, segment)
	}
}

// resolveMessageFile 解析消息文件的下载 URL。
func resolveMessageFile(ctx context.Context, client *Client, message *incomingMessage, selfID int64, data internal.Properties) string {
	if client == nil {
		return ""
	}
	var result struct {
		DownloadURL string `json:"download_url"`
	}
	params := map[string]any{"file_id": stringValue(data["file_id"])}
	endpoint := "get_group_file_download_url"
	if message.MessageScene == sceneGroup {
		params["group_id"] = message.PeerID
	} else if message.MessageScene == sceneFriend {
		endpoint = "get_private_file_download_url"
		params["user_id"] = message.PeerID
		params["file_hash"] = stringValue(data["file_hash"])
		params["is_self_send"] = message.SenderID == selfID
	} else {
		return ""
	}
	if client.Call(ctx, endpoint, params, &result) != nil {
		return ""
	}
	return result.DownloadURL
}

// resolveUploadedFile 解析文件上传通知的下载 URL。
func resolveUploadedFile(ctx context.Context, client *Client, eventType string, data internal.Properties, selfID int64, fileID string) string {
	message := &incomingMessage{MessageScene: sceneGroup, PeerID: int64Value(data["group_id"]), SenderID: int64Value(data["user_id"])}
	if eventType == "friend_file_upload" {
		message.MessageScene = sceneFriend
		message.PeerID = int64Value(data["user_id"])
	}
	fileData := internal.Properties{"file_id": fileID, "file_hash": data["file_hash"]}
	return resolveMessageFile(ctx, client, message, selfID, fileData)
}

// noticeRoomID 推导通知事件的房间 ID。
func noticeRoomID(eventType string, data internal.Properties, selfID int64) string {
	if eventType == "message_recall" || eventType == "peer_pin_change" {
		return milkyRoomID(stringValue(data["message_scene"]), int64Value(data["peer_id"]))
	}
	if groupID := int64Value(data["group_id"]); groupID != 0 {
		return milkyRoomID(sceneGroup, groupID)
	}
	userID := firstNonZero(int64Value(data["user_id"]), int64Value(data["initiator_id"]), selfID)
	return milkyRoomID(sceneFriend, userID)
}

// noticeDescription 为已知通知事件渲染用户可见文本。
func noticeDescription(eventType string, data internal.Properties) string {
	user := stringValue(firstNonNil(data["user_id"], data["initiator_id"], data["sender_id"]))
	operator := stringValue(data["operator_id"])
	switch eventType {
	case "bot_offline":
		return "机器人离线：" + stringValue(data["reason"])
	case "peer_pin_change":
		return conditionalText(boolValue(data["is_pinned"]), "会话已置顶", "会话已取消置顶")
	case "friend_request":
		return fmt.Sprintf("收到来自 %s 的好友请求：%s", user, stringValue(data["comment"]))
	case "group_join_request":
		return fmt.Sprintf("%s 申请加入群聊：%s", user, stringValue(data["comment"]))
	case "group_invited_join_request":
		return fmt.Sprintf("%s 邀请 %s 加入群聊", user, stringValue(data["target_user_id"]))
	case "group_invitation":
		return fmt.Sprintf("%s 邀请机器人加入群聊", user)
	case "friend_nudge":
		return strings.TrimSpace(user + " " + stringValue(data["display_action"]) + stringValue(data["display_suffix"]))
	case "group_nudge":
		action := stringValue(data["display_action"]) + stringValue(data["display_suffix"])
		return strings.TrimSpace(stringValue(data["sender_id"]) + " " + action + " " + stringValue(data["receiver_id"]))
	case "group_admin_change":
		return conditionalText(boolValue(data["is_set"]), user+" 被设为管理员", user+" 被取消管理员")
	case "group_essence_message_change":
		return conditionalText(boolValue(data["is_set"]), "消息被设为精华", "消息被取消精华")
	case "group_member_increase":
		return user + " 加入了群聊"
	case "group_member_decrease":
		if operator != "" {
			return fmt.Sprintf("%s 被 %s 移出群聊", user, operator)
		}
		return user + " 离开了群聊"
	case "group_disband":
		return "群聊已解散"
	case "group_name_change":
		return "群名称变更为：" + stringValue(data["new_group_name"])
	case "group_mute":
		duration := int64Value(data["duration"])
		if duration == 0 {
			return user + " 已解除禁言"
		}
		return fmt.Sprintf("%s 被禁言 %d 秒", user, duration)
	case "group_whole_mute":
		return conditionalText(boolValue(data["is_mute"]), "群聊已开启全员禁言", "群聊已关闭全员禁言")
	}
	return ""
}

// eventProperties 将原始事件和负载嵌入事件额外字段。
func eventProperties(rawEvent, rawData []byte) internal.Properties {
	extra := internal.Properties{}
	var eventValue any
	var dataValue any
	_ = json.Unmarshal(rawEvent, &eventValue)
	_ = json.Unmarshal(rawData, &dataValue)
	extra["milky_event"] = eventValue
	extra["milky_data"] = dataValue
	return extra
}

// milkyRoomID 按会话场景和对端 ID 格式化房间 ID。
func milkyRoomID(scene string, peerID int64) string {
	switch scene {
	case sceneFriend:
		return "p:" + strconv.FormatInt(peerID, 10)
	case sceneTemp:
		return "t:" + strconv.FormatInt(peerID, 10)
	default:
		return strconv.FormatInt(peerID, 10)
	}
}

// milkyMessageID 按场景、对端和序列号格式化稳定消息 ID。
func milkyMessageID(scene string, peerID, messageSeq int64) string {
	return fmt.Sprintf("%s:%d:%d", scene, peerID, messageSeq)
}

// unixTime 转换 Unix 秒，零值回退为当前时间。
func unixTime(seconds int64) time.Time {
	if seconds == 0 {
		return time.Now()
	}
	return time.Unix(seconds, 0)
}

// stringValue 将任意 JSON 值渲染为字符串。
func stringValue(value any) string {
	if value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	case json.Number:
		return typed.String()
	case float64:
		return strconv.FormatInt(int64(typed), 10)
	default:
		return fmt.Sprint(value)
	}
}

// int64Value 将任意 JSON 值转换为整数。
func int64Value(value any) int64 {
	switch typed := value.(type) {
	case int64:
		return typed
	case int:
		return int64(typed)
	case float64:
		return int64(typed)
	case json.Number:
		result, _ := typed.Int64()
		return result
	case string:
		result, _ := strconv.ParseInt(typed, 10, 64)
		return result
	default:
		return 0
	}
}

// intValue 将任意 JSON 值转换为 int。
func intValue(value any) int {
	return int(int64Value(value))
}

// boolValue 将任意 JSON 值转换为 bool。
func boolValue(value any) bool {
	result, _ := value.(bool)
	return result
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

// firstNonNil 返回第一个非 nil 值，否则返回 nil。
func firstNonNil(values ...any) any {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

// conditionalText 按条件选择文本。
func conditionalText(condition bool, trueText, falseText string) string {
	if condition {
		return trueText
	}
	return falseText
}

// noticeEventID 从负载哈希推导稳定事件 ID。
func noticeEventID(envelope *eventEnvelope) string {
	hash := sha256.Sum256(envelope.Data)
	return fmt.Sprintf("%s:%d:%x", envelope.EventType, envelope.Time, hash[:8])
}
