package onebot

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"Relify/internal"
)

// oneBotEvent 是 OneBot 事件的扁平视图，承载各实现中所有已知字段。
type oneBotEvent struct {
	// Time 是事件的 unix 时间戳。
	Time int64 `json:"time"`
	// PostType 是顶层种类：message、notice、request 或 meta_event。
	PostType string `json:"post_type"`
	// MsgType 区分私聊与群聊消息。
	MsgType string `json:"message_type"`
	// SubType 细分通知或请求种类。
	SubType string `json:"sub_type"`
	// Notice 是通知类型。
	Notice string `json:"notice_type"`
	// Request 是请求类型。
	Request string `json:"request_type"`
	// MetaEvent 是元事件种类，例如心跳或生命周期。
	MetaEvent string `json:"meta_event_type"`
	// MsgID 是消息 ID。
	MsgID int64 `json:"message_id"`
	// MessageSeq 是消息序列号。
	MessageSeq int64 `json:"message_seq"`
	// GroupID 是群 ID。
	GroupID int64 `json:"group_id"`
	// UserID 是操作用户 ID。
	UserID int64 `json:"user_id"`
	// TargetID 是被操作的用户 ID。
	TargetID int64 `json:"target_id"`
	// Operator 是操作者用户 ID。
	Operator int64 `json:"operator_id"`
	// RawMsg 是原始 CQ 字符串消息。
	RawMsg string `json:"raw_message"`
	// Message 是原始消息段载荷。
	Message json.RawMessage `json:"message"`
	// Sender 是消息发送者描述符。
	Sender *oneBotSender `json:"sender"`
	// File 是上传通知附带的文件描述符。
	File *oneBotFile `json:"file"`
	// Comment 是请求附言。
	Comment string `json:"comment"`
	// Flag 是请求处理标志。
	Flag string `json:"flag"`
	// SelfID 是机器人账号 ID。
	SelfID int64 `json:"self_id"`
	// Duration 是禁言时长（秒）。
	Duration int `json:"duration"`
	// Honor 是群荣誉类型。
	Honor string `json:"honor_type"`
	// Code 是回应表情代码。
	Code string `json:"code"`
	// Count 是回应次数。
	Count int `json:"count"`
	// Raw 是解码后的完整事件映射，镜像到 Extra。
	Raw map[string]any `json:"-"`
	// IsAdd 表示回应是添加而非移除。
	IsAdd bool `json:"is_add"`
	// Likes 列出群消息回应的表情点赞。
	Likes []oneBotLike `json:"likes"`
	// PeerID 是私聊对端 ID。
	PeerID int64 `json:"peer_id"`
	// SenderID 是扩展协议上报的发送者 ID。
	SenderID int64 `json:"sender_id"`
	// CardNew 是新的群名片。
	CardNew string `json:"card_new"`
	// CardOld 是旧的群名片。
	CardOld string `json:"card_old"`
	// Content 是扩展通知的自由格式内容。
	Content string `json:"content"`
	// OperatorNick 是扩展通知的操作者昵称。
	OperatorNick string `json:"operator_nick"`
	// Times 是资料点赞次数。
	Times int `json:"times"`
	// NameNew 是新的群名称。
	NameNew string `json:"name_new"`
	// Title 是新的群头衔。
	Title string `json:"title"`
	// StatusText 是输入状态文本。
	StatusText string `json:"status_text"`
	// EventType 是扩展的数字事件类型。
	EventType int `json:"event_type"`
	// Tag 是离线原因标签。
	Tag string `json:"tag"`
	// Action 是戳一戳动作文本。
	Action string `json:"action"`
	// Suffix 是戳一戳后缀文本。
	Suffix string `json:"suffix"`
	// ActionImgURL 是戳一戳动作图片 URL。
	ActionImgURL string `json:"action_img_url"`
	// RawInfo 是扩展通知的原始信息载荷。
	RawInfo any `json:"raw_info"`
	// ShareLink 是闪传文件通知的分享链接。
	ShareLink string `json:"share_link"`
	// FileSetID 是闪传文件通知的文件集 ID。
	FileSetID string `json:"file_set_id"`
	// Files 列出闪传文件通知中的文件。
	Files []oneBotFlashFile `json:"files"`
	// DownloadedSize 是闪传传输的已下载大小。
	DownloadedSize int64 `json:"downloaded_size"`
	// TotalSize 是闪传传输的总大小。
	TotalSize int64 `json:"total_size"`
	// Speed 是闪传传输的速度。
	Speed int64 `json:"speed"`
	// RemainSeconds 是闪传传输的剩余时间。
	RemainSeconds int `json:"remain_seconds"`
}

// oneBotFlashFile 描述闪传文件通知中的一个文件。
type oneBotFlashFile struct {
	// Name 是文件名。
	Name string `json:"name"`
	// Size 是文件大小（字节）。
	Size int64 `json:"size"`
	// Path 是本地或远程文件路径。
	Path string `json:"path"`
}

// oneBotLike 是群消息的一个表情点赞。
type oneBotLike struct {
	// EmojiID 是表情 ID。
	EmojiID any `json:"emoji_id"`
	// Count 是点赞次数。
	Count int `json:"count"`
}

// oneBotSender 是消息事件的发送者描述符。
type oneBotSender struct {
	// Nickname 是发送者昵称。
	Nickname string `json:"nickname"`
	// Card 是存在时的群名片。
	Card string `json:"card"`
}

// oneBotFile 是群文件上传通知的文件描述符。
type oneBotFile struct {
	// ID 是文件 ID。
	ID string `json:"id"`
	// Name 是文件名。
	Name string `json:"name"`
	// Size 是文件大小（字节）。
	Size int64 `json:"size"`
	// BusID 是 URL 解析使用的文件分类 ID。
	BusID int64 `json:"busid"`
	// URL 是实现提供时的直接下载 URL。
	URL string `json:"url"`
}

// handleEvent 规范化原始 OneBot 载荷并提交给核心。
func handleEvent(ctx context.Context, api internal.API, client *Client, data []byte) {
	slog.Debug("[OneBot]Raw Event Received", "payload", string(data))
	var ob oneBotEvent
	if err := json.Unmarshal(data, &ob); err != nil {
		slog.Debug("[OneBot]Unparsed Event Ignored", "data_len", len(data))
		return
	}
	if ob.PostType == "meta_event" {
		if ob.MetaEvent == "heartbeat" {
			return
		}
	}
	evt := &internal.Event{
		Platform: "onebot",
		Time:     time.Unix(ob.Time, 0),
		Extra:    make(internal.Properties),
	}
	if ob.Time == 0 {
		evt.Time = time.Now()
	}
	var raw map[string]any
	_ = json.Unmarshal(data, &raw)
	ob.Raw = raw
	for k, v := range raw {
		evt.Extra[k] = v
	}
	if ob.GroupID != 0 {
		evt.RoomID = strconv.FormatInt(ob.GroupID, 10)
	} else if ob.UserID != 0 {
		evt.RoomID = "p:" + strconv.FormatInt(ob.UserID, 10)
	}
	if ob.UserID != 0 {
		name := strconv.FormatInt(ob.UserID, 10)
		if ob.Sender != nil {
			if ob.Sender.Card != "" {
				name = ob.Sender.Card
			} else if ob.Sender.Nickname != "" {
				name = ob.Sender.Nickname
			}
		}
		evt.Sender = &internal.Sender{
			ID:     strconv.FormatInt(ob.UserID, 10),
			Name:   name,
			Type:   internal.SenderUser,
			Avatar: fmt.Sprintf("https://q1.qlogo.cn/g?b=qq&nk=%d&s=640", ob.UserID),
		}
	} else {
		evt.Sender = &internal.Sender{ID: "system", Name: "System", Type: internal.SenderSystem}
	}
	switch ob.PostType {
	case "meta_event":
		evt.Type = internal.TypeNotice
		evt.ID = fmt.Sprintf("meta_%s_%d", ob.MetaEvent, ob.Time)
		evt.Segments = append(evt.Segments, internal.Segment{Type: internal.SegText, Text: fmt.Sprintf("OneBot 元事件: %s", firstNonEmpty(ob.MetaEvent, "unknown"))})
	case "message", "message_sent":
		processMessage(&ob, evt)
		if ob.PostType == "message_sent" && evt.Sender != nil {
			evt.Sender.Type = internal.SenderBot
		}
	case "notice":
		processNotice(&ob, evt)
	case "request":
		processRequest(&ob, evt)
	default:
		evt.Type = internal.TypeNotice
		evt.ID = fmt.Sprintf("event_%s_%d_%d", firstNonEmpty(ob.PostType, "unknown"), ob.Time, ob.SelfID)
		evt.Segments = append(evt.Segments, internal.Segment{Type: internal.SegText, Text: fmt.Sprintf("[OneBot 事件 %s]", firstNonEmpty(ob.PostType, "unknown"))})
	}
	resolveFileURLs(ctx, client, &ob, evt)
	if evt.Type != "" {
		api.Receive(ctx, evt)
	}
}

// processMessage 填充消息事件，并修正私聊的房间 ID。
func processMessage(src *oneBotEvent, dst *internal.Event) {
	dst.ID = strconv.FormatInt(src.MsgID, 10)
	dst.Type = internal.TypeMessage
	if src.MsgType != "group" {
		peerID := src.UserID
		if src.PostType == "message_sent" && src.TargetID != 0 {
			peerID = src.TargetID
		}
		dst.RoomID = "p:" + strconv.FormatInt(peerID, 10)
	}
	if len(src.Message) == 0 || string(src.Message) == "null" {
		encoded, _ := json.Marshal(src.RawMsg)
		parseSegments(encoded, dst)
	} else {
		parseSegments(src.Message, dst)
	}
	if len(dst.Segments) == 0 && src.RawMsg != "" {
		dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: src.RawMsg})
	}
}

// processNotice 将通知事件映射为撤回、回应、消息或通知事件。
func processNotice(src *oneBotEvent, dst *internal.Event) {
	dst.Type = internal.TypeNotice
	dst.ID = fmt.Sprintf("notice_%s_%d_%d", src.Notice, src.Time, src.UserID)
	switch src.Notice {
	case "group_recall", "friend_recall":
		dst.Type = internal.TypeRevoke
		dst.ID = fmt.Sprintf("revoke_%d_%d", src.MsgID, src.Time)
		dst.RefID = strconv.FormatInt(src.MsgID, 10)
		dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: "撤回了一条消息"})
	case "group_upload":
		dst.Type = internal.TypeMessage
		dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: "[上传群文件] "})
		if src.File != nil {
			fileInfo := &internal.FileInfo{
				ID:   src.File.ID,
				Name: src.File.Name,
				Size: src.File.Size,
				URL:  src.File.URL,
			}
			if fileInfo.ID == "" && src.File.BusID != 0 {
				fileInfo.ID = fmt.Sprintf("busid:%d", src.File.BusID)
			}
			extra := internal.Properties{}
			if src.File.BusID != 0 {
				extra["busid"] = src.File.BusID
			}
			dst.Segments = append(dst.Segments, internal.Segment{
				Type:  internal.SegFile,
				File:  fileInfo,
				Extra: extra,
			})
		}
	case "notify":
		switch src.SubType {
		case "poke":
			dst.ID = fmt.Sprintf("poke_%d_%d", src.UserID, src.Time)
			text := fmt.Sprintf("戳了戳 %d", src.TargetID)
			if src.Action != "" || src.Suffix != "" {
				text = strings.TrimSpace(strings.Join([]string{src.Action, src.Suffix}, " "))
			}
			dst.Segments = append(dst.Segments, internal.Segment{
				Type: internal.SegText,
				Text: text,
				Extra: internal.Properties{
					"action":         src.Action,
					"suffix":         src.Suffix,
					"action_img_url": src.ActionImgURL,
					"sender_id":      src.SenderID,
				},
			})
		case "honor":
			dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: fmt.Sprintf("获得了群荣誉: %s", firstNonEmpty(src.Honor, src.RawMsg))})
		case "group_reaction":
			dst.Type = internal.TypeReaction
			dst.RefID = strconv.FormatInt(src.MsgID, 10)
			dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegReaction, Text: firstNonEmpty(src.RawMsg, src.SubType)})
		case "gray_tip":
			dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: firstNonEmpty(src.Content, "群系统提示")})
		case "profile_like":
			name := firstNonEmpty(src.OperatorNick, strconv.FormatInt(src.Operator, 10))
			dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: fmt.Sprintf("%s 点赞了资料 %d 次", name, src.Times)})
		case "lucky_king":
			dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: fmt.Sprintf("成为红包运气王: %d", src.TargetID)})
		case "poke_recall":
			dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: "戳一戳提示已撤回", Extra: internal.Properties{"remove": true}})
		case "group_name":
			dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: "群名称变更为: " + src.NameNew})
		case "title":
			dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: "群头衔变更为: " + src.Title})
		case "input_status":
			dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: firstNonEmpty(src.StatusText, "输入状态变更")})
		default:
			dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: fmt.Sprintf("[%s]", src.SubType)})
		}
	case "group_increase":
		dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: "加入了群聊"})
	case "group_decrease":
		action := "离开群聊"
		if src.SubType == "kick" || src.SubType == "kick_me" {
			action = "被踢出群聊"
		} else if src.SubType == "disband" {
			action = "群聊已解散"
		}
		dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: action})
	case "group_msg_emoji_like", "reaction":
		dst.Type = internal.TypeReaction
		dst.RefID = strconv.FormatInt(src.MsgID, 10)
		remove := src.SubType == "remove" || (src.SubType == "" && !src.IsAdd)
		if src.Notice == "reaction" {
			if src.Operator != 0 {
				dst.Sender = oneBotUser(src.Operator)
			}
			text := firstNonEmpty(src.Code, src.RawMsg, src.SubType)
			dst.Segments = append(dst.Segments, internal.Segment{
				Type:  internal.SegReaction,
				Text:  text,
				Extra: internal.Properties{"count": src.Count, "remove": remove},
			})
		} else {
			for _, like := range src.Likes {
				dst.Segments = append(dst.Segments, internal.Segment{
					Type:  internal.SegReaction,
					Text:  stringValue(like.EmojiID),
					Extra: internal.Properties{"count": like.Count, "remove": remove},
				})
			}
		}
	case "friend_add":
		dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: "添加了好友"})
	case "group_admin":
		action := "被设为管理员"
		if src.SubType == "unset" {
			action = "被取消管理员"
		}
		dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: action})
	case "group_ban":
		action := "被禁言"
		if src.SubType == "lift_ban" || src.Duration == 0 {
			action = "被解除禁言"
		}
		dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: action})
	case "group_card":
		dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: fmt.Sprintf("群名片变更: %s -> %s", src.CardOld, src.CardNew)})
	case "essence":
		dst.RefID = strconv.FormatInt(src.MsgID, 10)
		action := "设为了精华消息"
		if src.SubType == "delete" {
			action = "取消了精华消息"
		}
		dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: action})
	case "online_file_receive", "online_file_send":
		dst.RoomID = "p:" + strconv.FormatInt(src.PeerID, 10)
		text := fmt.Sprintf("[%s] %s", src.Notice, src.SubType)
		if src.File != nil {
			text = fmt.Sprintf("[%s] %s", src.Notice, firstNonEmpty(src.File.Name, src.File.ID))
		}
		dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: text})
		if src.File != nil {
			dst.Type = internal.TypeMessage
			dst.Segments = append(dst.Segments, internal.Segment{
				Type: internal.SegFile,
				File: &internal.FileInfo{ID: src.File.ID, Name: src.File.Name, Size: src.File.Size, URL: src.File.URL},
			})
		}
	case "group_dismiss":
		dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: "群聊已解散"})
	case "group_notice":
		dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: firstNonEmpty(src.Content, src.RawMsg, "群公告更新")})
	case "flash_file":
		dst.Segments = append(dst.Segments, internal.Segment{
			Type: internal.SegText,
			Text: fmt.Sprintf("闪传文件 %s", firstNonEmpty(src.Content, src.FileSetID, src.SubType)),
			Extra: internal.Properties{
				"share_link":      src.ShareLink,
				"file_set_id":     src.FileSetID,
				"files":           src.Files,
				"downloaded_size": src.DownloadedSize,
				"total_size":      src.TotalSize,
				"speed":           src.Speed,
				"remain_seconds":  src.RemainSeconds,
			},
		})
		for _, file := range src.Files {
			dst.Type = internal.TypeMessage
			dst.Segments = append(dst.Segments, internal.Segment{
				Type: internal.SegFile,
				File: &internal.FileInfo{ID: file.Name, Name: file.Name, Size: file.Size, URL: file.Path},
			})
		}
	case "bot_offline":
		message := ""
		_ = json.Unmarshal(src.Message, &message)
		dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: firstNonEmpty(message, src.Tag, "机器人离线")})
	default:
		dst.Segments = append(dst.Segments, internal.Segment{
			Type: internal.SegText,
			Text: fmt.Sprintf("[%s] %s", src.Notice, src.SubType),
		})
	}
}

// oneBotUser 以头像 URL 为 QQ 用户构建发送者。
func oneBotUser(userID int64) *internal.Sender {
	idValue := strconv.FormatInt(userID, 10)
	return &internal.Sender{ID: idValue, Name: idValue, Type: internal.SenderUser, Avatar: fmt.Sprintf("https://q1.qlogo.cn/g?b=qq&nk=%d&s=640", userID)}
}

// resolveFileURLs 通过实现的文件 API 补全缺失的文件 URL。
func resolveFileURLs(ctx context.Context, client *Client, source *oneBotEvent, event *internal.Event) {
	if client == nil {
		return
	}
	for i := range event.Segments {
		segment := &event.Segments[i]
		if segment.Type != internal.SegFile || segment.File == nil || segment.File.URL != "" || segment.File.ID == "" {
			continue
		}
		action := "get_private_file_url"
		params := map[string]any{"file_id": segment.File.ID, "user_id": source.UserID}
		if source.GroupID != 0 {
			action = "get_group_file_url"
			params = map[string]any{"group_id": source.GroupID, "file_id": segment.File.ID}
			if busID, ok := segment.Extra["busid"]; ok {
				params["busid"] = busID
			}
		}
		data, err := client.Call(ctx, action, params)
		if err != nil {
			slog.Debug("[OneBot]File URL Query Failed", "action", action, "file_id", segment.File.ID, "err", err)
			continue
		}
		var response struct {
			Data struct {
				URL string `json:"url"`
			} `json:"data"`
		}
		if json.Unmarshal(data, &response) == nil {
			segment.File.URL = response.Data.URL
		}
	}
}

// processRequest 将好友与群请求映射为通知事件。
func processRequest(src *oneBotEvent, dst *internal.Event) {
	dst.Type = internal.TypeNotice
	dst.ID = fmt.Sprintf("request_%s_%d_%d", src.Request, src.UserID, src.Time)
	dst.Extra["request_type"] = src.Request
	dst.Extra["sub_type"] = src.SubType
	dst.Extra["flag"] = src.Flag
	dst.Extra["target_id"] = src.TargetID
	label := "请求"
	if src.Request == "friend" {
		label = "好友请求"
	} else if src.Request == "group" && src.SubType == "invite" {
		label = "群邀请"
	} else if src.Request == "group" {
		label = "加群请求"
	}
	dst.Segments = append(dst.Segments, internal.Segment{
		Type: internal.SegText,
		Text: fmt.Sprintf("%s: %s", label, src.Comment),
	})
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

// parseSegments 将消息数组、单个对象或 CQ 字符串解析为消息段。
func parseSegments(raw json.RawMessage, dst *internal.Event) {
	var items []struct {
		Type string         `json:"type"`
		Data map[string]any `json:"data"`
	}
	if json.Unmarshal(raw, &items) != nil {
		var single struct {
			Type string         `json:"type"`
			Data map[string]any `json:"data"`
		}
		if json.Unmarshal(raw, &single) == nil && single.Type != "" {
			items = append(items, single)
		} else {
			var s string
			if json.Unmarshal(raw, &s) == nil {
				parseCQMessage(s, dst)
			}
			return
		}
	}
	for _, item := range items {
		seg := internal.Segment{Extra: internal.Properties{"onebot_type": item.Type, "onebot_data": item.Data}}
		for k, v := range item.Data {
			seg.Extra[k] = v
		}
		switch item.Type {
		case "text":
			if t, ok := item.Data["text"].(string); ok {
				seg.Type = internal.SegText
				seg.Text = t
			}
		case "image", "flash":
			seg.Type = internal.SegImage
			fillFileInfo(&seg, item.Data)
		case "record":
			seg.Type = internal.SegAudio
			fillFileInfo(&seg, item.Data)
		case "video":
			seg.Type = internal.SegVideo
			fillFileInfo(&seg, item.Data)
		case "file":
			seg.Type = internal.SegFile
			fillFileInfo(&seg, item.Data)
		case "at":
			if qq, ok := item.Data["qq"]; ok {
				idStr := fmt.Sprintf("%v", qq)
				seg.Type = internal.SegMention
				seg.ID = idStr
				seg.Text = "@" + idStr
				if name, ok := item.Data["name"].(string); ok {
					seg.Text = "@" + name
				}
			}
		case "reply":
			if id, ok := item.Data["id"]; ok {
				dst.RefID = fmt.Sprintf("%v", id)
			} else if seq, ok := item.Data["seq"]; ok {
				dst.RefID = fmt.Sprintf("%v", seq)
			}
		case "face":
			if id, ok := item.Data["id"]; ok {
				seg.Type = internal.SegText
				seg.Text = fmt.Sprintf("[表情:%v]", id)
			}
		case "mface":
			seg.Type = internal.SegText
			seg.Text = richSegmentText(item.Type, item.Data)
		case "marketface":
			if name, ok := item.Data["face_name"].(string); ok {
				seg.Type = internal.SegText
				seg.Text = fmt.Sprintf("[商城表情:%s]", name)
			} else {
				seg.Type = internal.SegText
				seg.Text = "[商城表情]"
			}
		case "location":
			title := fmt.Sprint(item.Data["title"])
			lat := fmt.Sprint(item.Data["lat"])
			lon := fmt.Sprint(item.Data["lon"])
			seg.Type = internal.SegText
			seg.Text = fmt.Sprintf("[位置: %s] (%s,%s)", title, lat, lon)
		case "node":
			seg.Type = internal.SegText
			seg.Text = fmt.Sprintf("[转发节点: %s]", firstNonEmpty(stringValue(item.Data["nickname"]), stringValue(item.Data["name"]), stringValue(item.Data["user_id"])))
		case "json", "xml":
			seg.Type = internal.SegText
			seg.Text = richSegmentText(item.Type, item.Data)
		case "share", "contact", "music", "dice", "rps", "shake", "poke",
			"gift", "forward", "markdown", "button", "keyboard", "inline_keyboard",
			"miniapp", "flash_file", "flash_transfer", "online_file":
			seg.Type = internal.SegText
			seg.Text = richSegmentText(item.Type, item.Data)
		default:
			seg.Type = internal.SegText
			seg.Text = fmt.Sprintf("[OneBot消息段: %s]", item.Type)
		}
		if seg.Type != "" {
			dst.Segments = append(dst.Segments, seg)
		}
	}
}

// stringValue 将任意 JSON 值渲染为字符串。
func stringValue(value any) string {
	if value == nil {
		return ""
	}
	return fmt.Sprint(value)
}

// richSegmentText 选取富文本消息段的第一个有意义字段。
func richSegmentText(kind string, data map[string]any) string {
	for _, key := range []string{"text", "content", "summary", "title", "name", "prompt", "url", "id"} {
		if value, ok := data[key]; ok && fmt.Sprint(value) != "" {
			return fmt.Sprintf("[%s] %v", kind, value)
		}
	}
	return fmt.Sprintf("[%s]", kind)
}

// parseCQMessage 将 CQ 码字符串拆分为文本与原生消息段。
func parseCQMessage(s string, dst *internal.Event) {
	for len(s) > 0 {
		idx := strings.Index(s, "[CQ:")
		if idx < 0 {
			if s != "" {
				dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: unescapeCQ(s)})
			}
			return
		}
		if idx > 0 {
			dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: unescapeCQ(s[:idx])})
			s = s[idx:]
		}
		end := strings.IndexByte(s, ']')
		if end < 0 {
			dst.Segments = append(dst.Segments, internal.Segment{Type: internal.SegText, Text: s})
			return
		}
		body := s[4:end]
		parts := strings.Split(body, ",")
		kind := ""
		data := map[string]any{}
		for i, part := range parts {
			kv := strings.SplitN(part, "=", 2)
			if i == 0 {
				kind = kv[0]
				continue
			}
			if len(kv) == 2 {
				data[kv[0]] = unescapeCQ(kv[1])
			}
		}
		if kind == "text" {
			dst.Segments = append(dst.Segments, internal.Segment{
				Type:  internal.SegText,
				Text:  fmt.Sprint(data["text"]),
				Extra: internal.Properties{"onebot_type": kind, "onebot_data": data},
			})
		} else {
			appendNativeSegment(kind, data, dst)
		}
		s = s[end+1:]
	}
}

// unescapeCQ 还原 CQ 码格式转义的字符。
func unescapeCQ(value string) string {
	return strings.NewReplacer("&#91;", "[", "&#93;", "]", "&#44;", ",", "&amp;", "&").Replace(value)
}

// appendNativeSegment 将单个 CQ 码转换为规范化消息段。
func appendNativeSegment(kind string, data map[string]any, dst *internal.Event) {
	seg := internal.Segment{Type: internal.SegText, Text: richSegmentText(kind, data), Extra: internal.Properties{"onebot_type": kind, "onebot_data": data}}
	switch kind {
	case "image", "flash":
		seg.Type = internal.SegImage
		fillFileInfo(&seg, data)
	case "record":
		seg.Type = internal.SegAudio
		fillFileInfo(&seg, data)
	case "video":
		seg.Type = internal.SegVideo
		fillFileInfo(&seg, data)
	case "file":
		seg.Type = internal.SegFile
		fillFileInfo(&seg, data)
	case "at":
		seg.Type = internal.SegMention
		seg.ID = fmt.Sprint(data["qq"])
		seg.Text = "@" + seg.ID
	case "reply":
		if id, ok := data["id"]; ok {
			dst.RefID = fmt.Sprint(id)
		} else {
			dst.RefID = fmt.Sprint(data["seq"])
		}
		return
	}
	dst.Segments = append(dst.Segments, seg)
}

// fillFileInfo 从消息段数据映射中提取文件元数据。
func fillFileInfo(seg *internal.Segment, data map[string]any) {
	f := &internal.FileInfo{}
	if v, ok := data["file_id"].(string); ok {
		f.ID = v
	} else if v, ok := data["file"].(string); ok {
		f.ID = v
	}
	if v, ok := data["name"].(string); ok {
		f.Name = v
	} else if v, ok := data["file_name"].(string); ok {
		f.Name = v
	} else if v, ok := data["file"].(string); ok {
		f.Name = v
	}
	if v, ok := data["url"].(string); ok {
		f.URL = v
	}
	if v, ok := data["size"]; ok {
		f.Size = parseSize(v)
	} else if v, ok := data["file_size"]; ok {
		f.Size = parseSize(v)
	}
	if v, ok := data["busid"]; ok {
		seg.Extra["busid"] = v
	}
	seg.File = f
}

// parseSize 解析可能以数字或字符串形式到达的大小值。
func parseSize(v any) int64 {
	switch i := v.(type) {
	case float64:
		return int64(i)
	case string:
		n, _ := strconv.ParseInt(i, 10, 64)
		return n
	case int:
		return int64(i)
	}
	return 0
}
