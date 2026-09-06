package kook

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"strings"

	"Relify/internal"
)

// sendEvent 按事件类型路由到对应的发送路径。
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

// sendMessage 发送 kmarkdown 文本并转传媒体分段。
func sendMessage(ctx context.Context, client *Client, api internal.API, roomID string, event *internal.Event) ([]internal.SendResult, error) {
	quote := mappedMessageID(api, event)
	var results []internal.SendResult
	if text := buildText(event); text != "" {
		if msgID, err := createMessage(ctx, client, roomID, 9, text, quote); err != nil {
			results = append(results, internal.SendResult{Error: err})
		} else {
			results = append(results, internal.SendResult{MsgID: msgID})
		}
	}
	for _, segment := range event.Segments {
		if segment.File == nil {
			continue
		}
		assetURL, err := uploadSegmentMedia(ctx, client, segment)
		if err != nil {
			results = append(results, internal.SendResult{Error: err})
			continue
		}
		if msgID, err := createMessage(ctx, client, roomID, mediaMessageType(segment), assetURL, quote); err != nil {
			results = append(results, internal.SendResult{Error: err})
		} else {
			results = append(results, internal.SendResult{MsgID: msgID})
		}
	}
	return results, nil
}

// editMessage 更新 kmarkdown 消息，无映射时回退为新消息。
func editMessage(ctx context.Context, client *Client, api internal.API, roomID string, event *internal.Event) ([]internal.SendResult, error) {
	target := mappedMessageID(api, event)
	if target == "" {
		return sendMessage(ctx, client, nil, roomID, event)
	}
	text := buildText(event)
	if text == "" {
		return sendMessage(ctx, client, nil, roomID, event)
	}
	client.markSent(target)
	params := map[string]any{"msg_id": target, "content": text}
	endpoint := "/message/update"
	if client.isDirect(roomID) {
		endpoint = "/direct-message/update"
	}
	if err := client.Call(ctx, http.MethodPost, endpoint, params, nil); err != nil {
		return []internal.SendResult{{Error: err}}, nil
	}
	return []internal.SendResult{{MsgID: target}}, nil
}

// deleteMessage 撤回已映射的消息。
func deleteMessage(ctx context.Context, client *Client, api internal.API, roomID string, event *internal.Event) ([]internal.SendResult, error) {
	target := mappedMessageID(api, event)
	if target == "" {
		return nil, fmt.Errorf("Kook Revoke Mapping Not Found")
	}
	client.markSent(target)
	if err := client.Call(ctx, http.MethodPost, "/message/delete", map[string]any{"msg_id": target}, nil); err != nil {
		return []internal.SendResult{{Error: err}}, nil
	}
	return nil, nil
}

// sendReaction 添加或移除 unicode 表情回应。
func sendReaction(ctx context.Context, client *Client, api internal.API, roomID string, event *internal.Event) ([]internal.SendResult, error) {
	target := mappedMessageID(api, event)
	if target == "" {
		return nil, fmt.Errorf("Kook Reaction Mapping Not Found")
	}
	var results []internal.SendResult
	for _, segment := range event.Segments {
		if segment.Type != internal.SegReaction {
			continue
		}
		emoji := segment.Text
		if emoji == "" || strings.Contains(emoji, ":") {
			continue
		}
		endpoint := "/message/add-reaction"
		if segment.Extra["remove"] == true {
			endpoint = "/message/delete-reaction"
		}
		params := map[string]any{"msg_id": target, "emoji": emoji}
		if err := client.Call(ctx, http.MethodPost, endpoint, params, nil); err != nil {
			results = append(results, internal.SendResult{Error: err})
		}
	}
	return results, nil
}

// createMessage 通过频道或私聊接口发布消息。
func createMessage(ctx context.Context, client *Client, roomID string, msgType int, content, quote string) (string, error) {
	params := map[string]any{"type": msgType, "content": content}
	endpoint := "/message/create"
	if client.isDirect(roomID) {
		params["chat_code"] = roomID
		endpoint = "/direct-message/create"
	} else {
		params["target_id"] = roomID
	}
	if quote != "" {
		params["quote"] = quote
	}
	var result struct {
		MsgID string `json:"msg_id"`
	}
	if err := client.Call(ctx, http.MethodPost, endpoint, params, &result); err != nil {
		return "", err
	}
	if result.MsgID == "" {
		return "", fmt.Errorf("Kook %s Returned No Message ID", endpoint)
	}
	client.markSent(result.MsgID)
	return result.MsgID, nil
}

// uploadSegmentMedia 下载源媒体并上传为 kook 资源。
func uploadSegmentMedia(ctx context.Context, client *Client, segment internal.Segment) (string, error) {
	fileURL := segment.File.URL
	if fileURL == "" {
		return "", fmt.Errorf("Media Download URL Missing: %s", segment.File.Name)
	}
	data, err := client.Download(ctx, fileURL, client.cfg.maxUpload())
	if err != nil {
		return "", fmt.Errorf("Media Downloading Failed: %w", err)
	}
	name := segment.File.Name
	if name == "" {
		name = path.Base(strings.SplitN(fileURL, "?", 2)[0])
	}
	if name == "" || name == "." || name == "/" {
		name = "file"
	}
	return client.UploadAsset(ctx, name, data)
}

// mediaMessageType 将分段类型映射为 kook 消息类型编号。
func mediaMessageType(segment internal.Segment) int {
	switch segment.Type {
	case internal.SegImage:
		return 2
	case internal.SegVideo:
		return 3
	default:
		return 4
	}
}

// buildText 将事件分段渲染为带发送者前缀的 kmarkdown 文本。
func buildText(event *internal.Event) string {
	var text strings.Builder
	if event.Sender != nil && event.Sender.Name != "" {
		fmt.Fprintf(&text, "[%s] ", event.Sender.Name)
	}
	for _, segment := range event.Segments {
		switch segment.Type {
		case internal.SegText:
			text.WriteString(segment.Text)
		case internal.SegMention:
			id := segment.ID
			if id == "" {
				id = "all"
			}
			fmt.Fprintf(&text, "(met)%s(met)", id)
		case internal.SegReaction:
			text.WriteString(segment.Text)
		}
	}
	return text.String()
}

// mappedMessageID 解析事件映射到的目标消息 ID。
func mappedMessageID(api internal.API, event *internal.Event) string {
	if api == nil || event.RefID == "" {
		return ""
	}
	target, _ := api.FindMapping(event.Platform, event.RefID, "kook")
	return target
}
