package discord

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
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

// sendMessage 发送文本内容并转传附件分段。
func sendMessage(ctx context.Context, client *Client, api internal.API, roomID string, event *internal.Event) ([]internal.SendResult, error) {
	reference := mappedMessageID(api, event)
	var results []internal.SendResult
	if text := buildContent(event); text != "" {
		params := map[string]any{"content": text}
		if reference != "" {
			params["message_reference"] = map[string]any{"message_id": reference}
		}
		var response struct {
			ID string `json:"id"`
		}
		if err := client.Call(ctx, http.MethodPost, "/channels/"+roomID+"/messages", params, &response); err != nil {
			results = append(results, internal.SendResult{Error: err})
		} else {
			client.markSent(response.ID)
			results = append(results, internal.SendResult{MsgID: response.ID})
		}
	}
	for _, segment := range event.Segments {
		if segment.File == nil {
			continue
		}
		if msgID, err := sendAttachment(ctx, client, roomID, segment, reference); err != nil {
			results = append(results, internal.SendResult{Error: err})
		} else {
			results = append(results, internal.SendResult{MsgID: msgID})
		}
	}
	return results, nil
}

// sendAttachment 下载源媒体并以附件形式发布。
func sendAttachment(ctx context.Context, client *Client, roomID string, segment internal.Segment, reference string) (string, error) {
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
	mimeType := segment.File.MimeType
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	payload := map[string]any{}
	if reference != "" {
		payload["message_reference"] = map[string]any{"message_id": reference}
	}
	var response struct {
		ID string `json:"id"`
	}
	if err := client.MultipartCall(ctx, "/channels/"+roomID+"/messages", name, mimeType, data, payload, &response); err != nil {
		return "", err
	}
	if response.ID == "" {
		return "", fmt.Errorf("Discord Upload Returned No Message ID")
	}
	client.markSent(response.ID)
	return response.ID, nil
}

// editMessage 修补已映射的消息，无映射时回退为新消息。
func editMessage(ctx context.Context, client *Client, api internal.API, roomID string, event *internal.Event) ([]internal.SendResult, error) {
	target := mappedMessageID(api, event)
	if target == "" {
		return sendMessage(ctx, client, nil, roomID, event)
	}
	text := buildContent(event)
	if text == "" {
		return sendMessage(ctx, client, nil, roomID, event)
	}
	client.markSent(target)
	var response struct {
		ID string `json:"id"`
	}
	if err := client.Call(ctx, http.MethodPatch, "/channels/"+roomID+"/messages/"+target, map[string]any{"content": text}, &response); err != nil {
		return []internal.SendResult{{Error: err}}, nil
	}
	return []internal.SendResult{{MsgID: target}}, nil
}

// deleteMessage 删除已映射的消息。
func deleteMessage(ctx context.Context, client *Client, api internal.API, roomID string, event *internal.Event) ([]internal.SendResult, error) {
	target := mappedMessageID(api, event)
	if target == "" {
		return nil, fmt.Errorf("Discord Revoke Mapping Not Found")
	}
	client.markSent(target)
	if err := client.Call(ctx, http.MethodDelete, "/channels/"+roomID+"/messages/"+target, nil, nil); err != nil {
		return []internal.SendResult{{Error: err}}, nil
	}
	return nil, nil
}

// sendReaction 添加或移除 unicode 表情回应。
func sendReaction(ctx context.Context, client *Client, api internal.API, roomID string, event *internal.Event) ([]internal.SendResult, error) {
	target := mappedMessageID(api, event)
	if target == "" {
		return nil, fmt.Errorf("Discord Reaction Mapping Not Found")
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
		action := http.MethodPut
		if segment.Extra["remove"] == true {
			action = http.MethodDelete
		}
		encoded := url.PathEscape(emoji)
		reactionPath := fmt.Sprintf("/channels/%s/messages/%s/reactions/%s/@me", roomID, target, encoded)
		client.markSent(target)
		if err := client.Call(ctx, action, reactionPath, nil, nil); err != nil {
			results = append(results, internal.SendResult{Error: err})
		}
	}
	return results, nil
}

// buildContent 将事件分段渲染为带提及标记的消息文本。
func buildContent(event *internal.Event) string {
	var text strings.Builder
	if event.Sender != nil && event.Sender.Name != "" {
		fmt.Fprintf(&text, "[%s] ", event.Sender.Name)
	}
	for _, segment := range event.Segments {
		switch segment.Type {
		case internal.SegText:
			text.WriteString(segment.Text)
		case internal.SegMention:
			if segment.ID != "" {
				fmt.Fprintf(&text, "<@%s>", segment.ID)
			} else {
				text.WriteString(segment.Text)
			}
			text.WriteByte(' ')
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
	target, _ := api.FindMapping(event.Platform, event.RefID, "discord")
	return target
}
