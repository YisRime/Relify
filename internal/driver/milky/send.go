package milky

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"Relify/internal"
)

// outgoingSegment 是外发 milky 消息的一个消息段。
type outgoingSegment struct {
	// Type 是消息段类型名称。
	Type string `json:"type"`
	// Data 是消息段负载。
	Data map[string]any `json:"data"`
}

// sendEvent 按事件类型将其路由到对应的发送路径。
func sendEvent(ctx context.Context, client *Client, api internal.API, node *internal.BridgeNode, event *internal.Event) ([]internal.SendResult, error) {
	switch event.Type {
	case internal.TypeMessage, internal.TypeNotice:
		return sendMessage(ctx, client, api, node, event)
	case internal.TypeRevoke:
		return recallMessage(ctx, client, api, node, event)
	case internal.TypeEdit:
		return replaceMessage(ctx, client, api, node, event)
	case internal.TypeReaction:
		return sendReaction(ctx, client, api, node, event)
	default:
		return nil, nil
	}
}

// sendMessage 发送渲染后的消息段并单独上传文件消息段。
func sendMessage(ctx context.Context, client *Client, api internal.API, node *internal.BridgeNode, event *internal.Event) ([]internal.SendResult, error) {
	scene, peerID, err := parseRoomID(node.RoomID)
	if err != nil {
		return nil, err
	}
	if scene == sceneTemp {
		return nil, fmt.Errorf("Milky Temp Session Sending Unsupported")
	}
	segments := make([]outgoingSegment, 0, len(event.Segments)+2)
	if replySeq, ok := mappedMessageSeq(api, event); ok {
		segments = append(segments, outgoingSegment{Type: "reply", Data: map[string]any{"message_seq": replySeq}})
	}
	if event.Sender != nil && event.Sender.Name != "" {
		segments = append(segments, outgoingSegment{Type: "text", Data: map[string]any{"text": "[" + event.Sender.Name + "] "}})
	}
	var files []internal.Segment
	for _, segment := range event.Segments {
		if segment.Type == internal.SegFile {
			files = append(files, segment)
			continue
		}
		if converted := convertSegment(ctx, client, event.Platform, segment); converted != nil {
			segments = append(segments, *converted)
		}
	}
	results := make([]internal.SendResult, 0, 1+len(files))
	if len(segments) > 0 {
		endpoint := "send_group_message"
		params := map[string]any{"group_id": peerID, "message": segments}
		if scene == sceneFriend {
			endpoint = "send_private_message"
			params = map[string]any{"user_id": peerID, "message": segments}
		}
		var response struct {
			MessageSeq *int64 `json:"message_seq"`
		}
		if err := client.Call(ctx, endpoint, params, &response); err != nil {
			results = append(results, internal.SendResult{Error: err})
		} else if response.MessageSeq == nil {
			results = append(results, internal.SendResult{Error: fmt.Errorf("Milky %s Returned No Message Seq", endpoint)})
		} else {
			results = append(results, internal.SendResult{MsgID: milkyMessageID(scene, peerID, *response.MessageSeq)})
		}
	}
	for _, file := range files {
		results = append(results, uploadFile(ctx, client, scene, peerID, event.Platform, file))
	}
	return results, nil
}

// recallMessage 按序列号撤回已映射的消息。
func recallMessage(ctx context.Context, client *Client, api internal.API, node *internal.BridgeNode, event *internal.Event) ([]internal.SendResult, error) {
	scene, peerID, err := parseRoomID(node.RoomID)
	if err != nil {
		return nil, err
	}
	messageSeq, ok := mappedMessageSeq(api, event)
	if !ok {
		return nil, fmt.Errorf("Milky Recall Mapping Not Found")
	}
	endpoint := "recall_group_message"
	params := map[string]any{"group_id": peerID, "message_seq": messageSeq}
	if scene == sceneFriend {
		endpoint = "recall_private_message"
		params = map[string]any{"user_id": peerID, "message_seq": messageSeq}
	} else if scene == sceneTemp {
		return nil, fmt.Errorf("Milky Temp Session Recall Unsupported")
	}
	if err := client.Call(ctx, endpoint, params, nil); err != nil {
		return []internal.SendResult{{Error: err}}, nil
	}
	return nil, nil
}

// replaceMessage 撤回旧消息并重发内容。
func replaceMessage(ctx context.Context, client *Client, api internal.API, node *internal.BridgeNode, event *internal.Event) ([]internal.SendResult, error) {
	_, _ = recallMessage(ctx, client, api, node, event)
	replacement := *event
	replacement.RefID = ""
	return sendMessage(ctx, client, nil, node, &replacement)
}

// sendReaction 添加或移除群消息表情回应。
func sendReaction(ctx context.Context, client *Client, api internal.API, node *internal.BridgeNode, event *internal.Event) ([]internal.SendResult, error) {
	scene, groupID, err := parseRoomID(node.RoomID)
	if err != nil {
		return nil, err
	}
	if scene != sceneGroup {
		return nil, fmt.Errorf("Milky Reaction Supports Group Only")
	}
	messageSeq, ok := mappedMessageSeq(api, event)
	if !ok {
		return nil, fmt.Errorf("Milky Reaction Mapping Not Found")
	}
	var results []internal.SendResult
	for _, segment := range event.Segments {
		if segment.Type != internal.SegReaction || segment.Text == "" {
			continue
		}
		reactionType, _ := segment.Extra["reaction_type"].(string)
		if reactionType != "emoji" {
			reactionType = "face"
		}
		err := client.Call(ctx, "send_group_message_reaction", map[string]any{
			"group_id":      groupID,
			"message_seq":   messageSeq,
			"reaction":      segment.Text,
			"reaction_type": reactionType,
			"is_add":        segment.Extra["remove"] != true,
		}, nil)
		if err != nil {
			results = append(results, internal.SendResult{Error: err})
		}
	}
	return results, nil
}

// convertSegment 将一个消息段转换为外发消息段。
func convertSegment(ctx context.Context, client *Client, sourcePlatform string, segment internal.Segment) *outgoingSegment {
	if sourcePlatform == "milky" {
		kind, _ := segment.Extra["milky_type"].(string)
		data := propertiesMap(segment.Extra["milky_data"])
		switch kind {
		case "face":
			return &outgoingSegment{Type: "face", Data: map[string]any{
				"face_id":  stringValue(data["face_id"]),
				"is_large": boolValue(data["is_large"]),
			}}
		case "light_app":
			if payload := stringValue(data["json_payload"]); payload != "" {
				return &outgoingSegment{Type: "light_app", Data: map[string]any{"json_payload": payload}}
			}
		}
	}
	switch segment.Type {
	case internal.SegText:
		if segment.Text != "" {
			return &outgoingSegment{Type: "text", Data: map[string]any{"text": segment.Text}}
		}
	case internal.SegMention:
		if segment.ID == "all" || segment.Text == "@room" {
			return &outgoingSegment{Type: "mention_all", Data: map[string]any{}}
		}
		if userID := numericID(segment.ID); userID != 0 {
			return &outgoingSegment{Type: "mention", Data: map[string]any{"user_id": userID}}
		}
		return &outgoingSegment{Type: "text", Data: map[string]any{"text": "@" + segment.Text + " "}}
	case internal.SegImage, internal.SegAudio, internal.SegVideo:
		uri := mediaURI(ctx, client, sourcePlatform, segment)
		if uri == "" {
			return nil
		}
		kind := "image"
		if segment.Type == internal.SegAudio {
			kind = "record"
		} else if segment.Type == internal.SegVideo {
			kind = "video"
		}
		data := map[string]any{"uri": uri}
		if kind == "image" {
			subType := "normal"
			if sourcePlatform == "milky" {
				nativeData := propertiesMap(segment.Extra["milky_data"])
				if value := stringValue(nativeData["sub_type"]); value == "sticker" {
					subType = value
				}
			}
			data["sub_type"] = subType
			if segment.Text != "" {
				data["summary"] = segment.Text
			}
		}
		return &outgoingSegment{Type: kind, Data: data}
	case internal.SegReaction:
		if segment.Text != "" {
			return &outgoingSegment{Type: "text", Data: map[string]any{"text": segment.Text}}
		}
	}
	return nil
}

// uploadFile 将文件消息段上传到群或私聊端点。
func uploadFile(ctx context.Context, client *Client, scene string, peerID int64, sourcePlatform string, segment internal.Segment) internal.SendResult {
	if segment.File == nil {
		return internal.SendResult{Error: fmt.Errorf("Milky File Metadata Missing")}
	}
	uri := mediaURI(ctx, client, sourcePlatform, segment)
	if uri == "" {
		return internal.SendResult{Error: fmt.Errorf("Milky File URI Missing: %s", segment.File.Name)}
	}
	name := firstNonEmpty(segment.File.Name, "attachment")
	endpoint := "upload_group_file"
	params := map[string]any{"group_id": peerID, "parent_folder_id": "/", "file_uri": uri, "file_name": name}
	if scene == sceneFriend {
		endpoint = "upload_private_file"
		params = map[string]any{"user_id": peerID, "file_uri": uri, "file_name": name}
	} else if scene == sceneTemp {
		return internal.SendResult{Error: fmt.Errorf("Milky Temp Session Upload Unsupported")}
	}
	var response struct {
		FileID string `json:"file_id"`
	}
	if err := client.Call(ctx, endpoint, params, &response); err != nil {
		return internal.SendResult{Error: err}
	}
	if response.FileID == "" {
		return internal.SendResult{Error: fmt.Errorf("Milky %s Returned No File ID", endpoint)}
	}
	client.markSentFile(response.FileID)
	return internal.SendResult{MsgID: fmt.Sprintf("file:%s:%d:%s", scene, peerID, response.FileID)}
}

// mediaURI 解析用于发送或上传媒体消息段的 URI。
func mediaURI(ctx context.Context, client *Client, sourcePlatform string, segment internal.Segment) string {
	if segment.File == nil {
		return ""
	}
	if segment.File.URL != "" {
		return segment.File.URL
	}
	if sourcePlatform == "milky" && segment.File.ID != "" {
		var response struct {
			URL string `json:"url"`
		}
		if client.Call(ctx, "get_resource_temp_url", map[string]any{"resource_id": segment.File.ID}, &response) == nil {
			return response.URL
		}
	}
	if strings.Contains(segment.File.ID, "://") || strings.HasPrefix(segment.File.ID, "base64://") {
		return segment.File.ID
	}
	return ""
}

// mappedMessageSeq 解析事件的目标消息序列号。
func mappedMessageSeq(api internal.API, event *internal.Event) (int64, bool) {
	if event.RefID == "" {
		return 0, false
	}
	target := event.RefID
	if api != nil {
		if mapped, ok := api.FindMapping(event.Platform, event.RefID, "milky"); ok {
			target = mapped
		}
	}
	_, _, messageSeq, err := parseMessageID(target)
	return messageSeq, err == nil
}

// parseRoomID 将房间 ID 拆分为场景和对端 ID。
func parseRoomID(roomID string) (string, int64, error) {
	scene := sceneGroup
	value := roomID
	if strings.HasPrefix(roomID, "p:") {
		scene = sceneFriend
		value = strings.TrimPrefix(roomID, "p:")
	} else if strings.HasPrefix(roomID, "t:") {
		scene = sceneTemp
		value = strings.TrimPrefix(roomID, "t:")
	}
	peerID, err := strconv.ParseInt(value, 10, 64)
	if err != nil || peerID == 0 {
		return "", 0, fmt.Errorf("Milky Room ID Invalid: %s", roomID)
	}
	return scene, peerID, nil
}

// parseMessageID 将消息 ID 拆分为场景、对端和序列号。
func parseMessageID(messageID string) (string, int64, int64, error) {
	parts := strings.Split(messageID, ":")
	if len(parts) != 3 {
		return "", 0, 0, fmt.Errorf("Milky Message ID Invalid: %s", messageID)
	}
	peerID, peerErr := strconv.ParseInt(parts[1], 10, 64)
	messageSeq, seqErr := strconv.ParseInt(parts[2], 10, 64)
	if peerErr != nil || seqErr != nil {
		return "", 0, 0, fmt.Errorf("Milky Message ID Invalid: %s", messageID)
	}
	return parts[0], peerID, messageSeq, nil
}

// numericID 解析用户 ID 并忽略私聊前缀。
func numericID(value string) int64 {
	value = strings.TrimPrefix(value, "p:")
	result, _ := strconv.ParseInt(value, 10, 64)
	return result
}

// propertiesMap 将额外字段值转换为属性映射。
func propertiesMap(value any) internal.Properties {
	switch typed := value.(type) {
	case internal.Properties:
		return typed
	case map[string]any:
		return internal.Properties(typed)
	default:
		return nil
	}
}
