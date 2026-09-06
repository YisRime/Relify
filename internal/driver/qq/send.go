package qq

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"Relify/internal"
)

// sendEvent 按事件类型将事件路由到对应的发送路径。
func sendEvent(ctx context.Context, client *Client, api internal.API, roomID string, event *internal.Event) ([]internal.SendResult, error) {
	switch event.Type {
	case internal.TypeRevoke:
		return deleteMessage(ctx, client, api, roomID, event)
	case internal.TypeEdit:
		return editMessage(ctx, client, api, roomID, event)
	case internal.TypeReaction:
		return sendReaction(ctx, client, api, roomID, event)
	case internal.TypeMessage, internal.TypeNotice:
		return sendMessage(ctx, client, api, roomID, event)
	default:
		return nil, nil
	}
}

// sendMessage 发送文本与媒体，媒体需先换取 file_info。
func sendMessage(ctx context.Context, client *Client, api internal.API, roomID string, event *internal.Event) ([]internal.SendResult, error) {
	var results []internal.SendResult
	quote := mappedMessageID(api, event)
	passiveID, passiveOK := client.lastMsg(roomID)
	if text := buildText(event, roomKind(roomID)); text != "" {
		if msgID, err := postText(ctx, client, roomID, text, passiveID, passiveOK, quote); err != nil {
			results = append(results, internal.SendResult{Error: err})
		} else {
			results = append(results, internal.SendResult{MsgID: msgID})
		}
	}
	for _, segment := range event.Segments {
		if segment.File == nil {
			continue
		}
		kind := roomKind(roomID)
		if kind == roomGroup || kind == roomC2C {
			fileInfo, err := uploadMedia(ctx, client, roomID, segment)
			if err != nil {
				results = append(results, internal.SendResult{Error: err})
				continue
			}
			if msgID, err := postMedia(ctx, client, roomID, fileInfo, passiveID, passiveOK); err != nil {
				results = append(results, internal.SendResult{Error: err})
			} else {
				results = append(results, internal.SendResult{MsgID: msgID})
			}
			continue
		}
		if msgID, err := postText(ctx, client, roomID, mediaLinkText(segment), passiveID, passiveOK, ""); err != nil {
			results = append(results, internal.SendResult{Error: err})
		} else {
			results = append(results, internal.SendResult{MsgID: msgID})
		}
	}
	return results, nil
}

// editMessage 仅编辑机器人自己发送的频道消息。
func editMessage(ctx context.Context, client *Client, api internal.API, roomID string, event *internal.Event) ([]internal.SendResult, error) {
	target := mappedMessageID(api, event)
	if target == "" {
		return nil, fmt.Errorf("Edit Mapping Not Found")
	}
	kind := roomKind(roomID)
	if kind != roomGuild && kind != roomDM {
		return nil, fmt.Errorf("Group And C2C Message Editing Unsupported")
	}
	text := buildText(event, kind)
	if text == "" {
		return nil, nil
	}
	client.markSent(target)
	var err error
	if kind == roomDM {
		guild, guildErr := dmGuildOrError(client, roomID)
		if guildErr != nil {
			return []internal.SendResult{{Error: guildErr}}, nil
		}
		err = client.Call(ctx, http.MethodPatch,
			fmt.Sprintf("/dms/%s/messages/%s", url.PathEscape(guild), url.PathEscape(target)),
			map[string]any{"content": text, "msg_id": target}, nil)
	} else {
		channel := strings.TrimPrefix(roomID, roomGuild)
		err = client.Call(ctx, http.MethodPatch,
			fmt.Sprintf("/channels/%s/messages/%s", url.PathEscape(channel), url.PathEscape(target)),
			map[string]any{"content": text, "msg_id": target}, nil)
	}
	if err != nil {
		return []internal.SendResult{{Error: err}}, nil
	}
	return []internal.SendResult{{MsgID: target}}, nil
}

// deleteMessage 仅撤回机器人自己发送的频道消息。
func deleteMessage(ctx context.Context, client *Client, api internal.API, roomID string, event *internal.Event) ([]internal.SendResult, error) {
	target := mappedMessageID(api, event)
	if target == "" {
		return nil, fmt.Errorf("Revoke Mapping Not Found")
	}
	kind := roomKind(roomID)
	if kind != roomGuild && kind != roomDM {
		return nil, fmt.Errorf("Group And C2C Message Revoking Unsupported")
	}
	client.markSent(target)
	var err error
	if kind == roomDM {
		guild, guildErr := dmGuildOrError(client, roomID)
		if guildErr != nil {
			return []internal.SendResult{{Error: guildErr}}, nil
		}
		err = client.Call(ctx, http.MethodDelete, fmt.Sprintf("/dms/%s/messages/%s?hidetip=false", url.PathEscape(guild), url.PathEscape(target)), nil, nil)
	} else {
		channel := strings.TrimPrefix(roomID, roomGuild)
		err = client.Call(ctx, http.MethodDelete, fmt.Sprintf("/channels/%s/messages/%s?hidetip=false", url.PathEscape(channel), url.PathEscape(target)), nil, nil)
	}
	if err != nil {
		return []internal.SendResult{{Error: err}}, nil
	}
	return nil, nil
}

// sendReaction 添加或移除数字系统表情回应。
func sendReaction(ctx context.Context, client *Client, api internal.API, roomID string, event *internal.Event) ([]internal.SendResult, error) {
	target := mappedMessageID(api, event)
	if target == "" {
		return nil, fmt.Errorf("Reaction Mapping Not Found")
	}
	kind := roomKind(roomID)
	if kind != roomGuild && kind != roomDM {
		return nil, fmt.Errorf("Group And C2C Reaction Unsupported")
	}
	channel := strings.TrimPrefix(roomID, roomGuild)
	var results []internal.SendResult
	for _, segment := range event.Segments {
		if segment.Type != internal.SegReaction {
			continue
		}
		emoji := segment.Text
		if emoji == "" || !isFaceID(emoji) {
			continue
		}
		method := http.MethodPut
		if segment.Extra["remove"] == true {
			method = http.MethodDelete
		}
		endpoint := fmt.Sprintf("/channels/%s/messages/%s/reactions/0/%s", url.PathEscape(channel), url.PathEscape(target), url.PathEscape(emoji))
		if err := client.Call(ctx, method, endpoint, nil, nil); err != nil {
			results = append(results, internal.SendResult{Error: err})
		}
	}
	return results, nil
}

// postText 发布携带被动回复字段的文本消息。
func postText(ctx context.Context, client *Client, roomID, content, passiveID string, passiveOK bool, quote string) (string, error) {
	kind := roomKind(roomID)
	params := map[string]any{"content": content, "msg_type": 0}
	endpoint, err := messageEndpoint(client, roomID, kind)
	if err != nil {
		return "", err
	}
	if passiveID != "" && passiveOK {
		params["msg_id"] = passiveID
		params["msg_seq"] = client.nextReplySeq(passiveID)
	}
	if quote != "" && kind == roomGuild {
		params["message_reference"] = map[string]string{"message_id": quote}
	}
	var result struct {
		ID string `json:"id"`
	}
	if err := client.Call(ctx, http.MethodPost, endpoint, params, &result); err != nil {
		return "", err
	}
	if result.ID == "" {
		return "", fmt.Errorf("Message ID Returning Failed: %s", endpoint)
	}
	client.markSent(result.ID)
	return result.ID, nil
}

// postMedia 发布携带 file_info 句柄的富媒体消息。
func postMedia(ctx context.Context, client *Client, roomID, fileInfo, passiveID string, passiveOK bool) (string, error) {
	params := map[string]any{"msg_type": 7, "media": map[string]string{"file_info": fileInfo}}
	endpoint, err := messageEndpoint(client, roomID, roomKind(roomID))
	if err != nil {
		return "", err
	}
	if passiveID != "" && passiveOK {
		params["msg_id"] = passiveID
		params["msg_seq"] = client.nextReplySeq(passiveID)
	}
	var result struct {
		ID string `json:"id"`
	}
	if err := client.Call(ctx, http.MethodPost, endpoint, params, &result); err != nil {
		return "", err
	}
	if result.ID == "" {
		return "", fmt.Errorf("Message ID Returning Failed: %s", endpoint)
	}
	client.markSent(result.ID)
	return result.ID, nil
}

// messageEndpoint 按房间类型构建消息端点。
func messageEndpoint(client *Client, roomID, kind string) (string, error) {
	target := strings.TrimPrefix(roomID, kind)
	switch kind {
	case roomGroup:
		return "/v2/groups/" + url.PathEscape(target) + "/messages", nil
	case roomC2C:
		return "/v2/users/" + url.PathEscape(target) + "/messages", nil
	case roomGuild:
		return "/channels/" + url.PathEscape(target) + "/messages", nil
	case roomDM:
		guild, err := dmGuildOrError(client, roomID)
		if err != nil {
			return "", err
		}
		return "/dms/" + url.PathEscape(guild) + "/messages?guild_id=" + url.QueryEscape(guild), nil
	}
	return "", fmt.Errorf("Unknown QQ Room Type: %s", roomID)
}

// dmGuildOrError 返回频道私信房间的来源服务器。
func dmGuildOrError(client *Client, roomID string) (string, error) {
	guild := client.dmGuild(strings.TrimPrefix(roomID, roomDM))
	if guild == "" {
		return "", errors.New("DM Guild Not Ready, User Messaging Bot First")
	}
	return guild, nil
}

// uploadMedia 将媒体 URL 换取为 file_info 句柄。
func uploadMedia(ctx context.Context, client *Client, roomID string, segment internal.Segment) (string, error) {
	fileURL := segment.File.URL
	if fileURL == "" {
		return "", fmt.Errorf("Media Download URL Missing: %s", segment.File.Name)
	}
	fileType := mediaFileType(segment)
	endpoint := "/v2/users/" + url.PathEscape(strings.TrimPrefix(roomID, roomC2C)) + "/files"
	if roomKind(roomID) == roomGroup {
		endpoint = "/v2/groups/" + url.PathEscape(strings.TrimPrefix(roomID, roomGroup)) + "/files"
	}
	var result struct {
		FileUUID string `json:"file_uuid"`
		FileInfo string `json:"file_info"`
	}
	if err := client.Call(ctx, http.MethodPost, endpoint, map[string]any{
		"file_type":    fileType,
		"url":          fileURL,
		"srv_send_msg": false,
	}, &result); err != nil {
		return "", fmt.Errorf("Media Uploading Failed: %w", err)
	}
	if result.FileInfo == "" {
		return "", fmt.Errorf("File Info Returning Failed: %s", endpoint)
	}
	return result.FileInfo, nil
}

// mediaFileType 将消息段类型映射为平台文件类型编号。
func mediaFileType(segment internal.Segment) int {
	switch segment.Type {
	case internal.SegImage:
		return 1
	case internal.SegVideo:
		return 2
	case internal.SegAudio:
		return 3
	default:
		return 4
	}
}

// mediaLinkText 将媒体消息段渲染为频道可用的链接文本。
func mediaLinkText(segment internal.Segment) string {
	label := "文件"
	switch segment.Type {
	case internal.SegImage:
		label = "图片"
	case internal.SegVideo:
		label = "视频"
	case internal.SegAudio:
		label = "语音"
	}
	name := segment.File.Name
	if name == "" || name == "." || name == "/" {
		name = label
	}
	return fmt.Sprintf("[%s] %s", name, segment.File.URL)
}

// isFaceID 报告表情文本是否为数字系统表情 ID。
func isFaceID(emoji string) bool {
	if emoji == "" {
		return false
	}
	for _, r := range emoji {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// buildText 将事件消息段渲染为带发送者前缀的消息文本。
func buildText(event *internal.Event, kind string) string {
	var content strings.Builder
	for _, segment := range event.Segments {
		switch segment.Type {
		case internal.SegText, internal.SegReaction:
			content.WriteString(segment.Text)
		case internal.SegMention:
			if (kind == roomGuild || kind == roomDM) && segment.ID != "" {
				fmt.Fprintf(&content, "<@%s>", segment.ID)
			} else if segment.Text != "" {
				content.WriteString("@" + segment.Text)
			}
		}
	}
	if content.Len() == 0 {
		return ""
	}
	if event.Sender != nil && event.Sender.Name != "" {
		return strings.TrimRight(fmt.Sprintf("[%s] %s", event.Sender.Name, content.String()), " ")
	}
	return strings.TrimRight(content.String(), " ")
}

// mappedMessageID 解析事件映射后的目标消息 ID。
func mappedMessageID(api internal.API, event *internal.Event) string {
	if api == nil || event.RefID == "" {
		return ""
	}
	target, _ := api.FindMapping(event.Platform, event.RefID, "qq")
	return target
}
