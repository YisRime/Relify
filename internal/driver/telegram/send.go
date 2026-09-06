package telegram

import (
	"context"
	"fmt"
	"strings"

	"Relify/internal"
)

// sendEvent 将事件路由到与其类型匹配的发送路径。
func sendEvent(ctx context.Context, client *Client, api internal.API, node *internal.BridgeNode, event *internal.Event) ([]internal.SendResult, error) {
	switch event.Type {
	case internal.TypeRevoke:
		return deleteMessage(ctx, client, api, node, event)
	case internal.TypeEdit:
		return editMessage(ctx, client, api, node, event)
	case internal.TypeReaction:
		return sendReaction(ctx, client, api, node, event)
	case internal.TypeMessage, internal.TypeNotice:
		return sendMessage(ctx, client, api, node, event)
	default:
		return nil, nil
	}
}

// sendMessage 发送文本内容和附加媒体分段。
func sendMessage(ctx context.Context, client *Client, api internal.API, node *internal.BridgeNode, event *internal.Event) ([]internal.SendResult, error) {
	text := buildText(event)
	replyID := mappedMessageID(api, event, "telegram")
	var results []internal.SendResult
	if text != "" {
		params := map[string]any{"chat_id": node.RoomID, "text": text}
		if replyID != "" {
			params["reply_parameters"] = map[string]any{"message_id": telegramAPIMessageID(replyID)}
		}
		result, err := callMessageAPI(ctx, client, "sendMessage", node.RoomID, params)
		if err != nil {
			results = append(results, internal.SendResult{Error: err})
		} else {
			results = append(results, result)
		}
	}
	for _, segment := range event.Segments {
		if segment.File == nil {
			continue
		}
		file := segment.File.URL
		if file == "" {
			file = segment.File.ID
		}
		if file == "" {
			continue
		}
		action, field := "sendDocument", "document"
		mediaKind, _ := segment.Extra["telegram_media"].(string)
		switch segment.Type {
		case internal.SegImage:
			action, field = "sendPhoto", "photo"
		case internal.SegAudio:
			action, field = "sendAudio", "audio"
		case internal.SegVideo:
			action, field = "sendVideo", "video"
		case internal.SegFile:
		default:
			continue
		}
		switch mediaKind {
		case "sticker":
			action, field = "sendSticker", "sticker"
		case "voice":
			action, field = "sendVoice", "voice"
		case "animation":
			action, field = "sendAnimation", "animation"
		case "video_note":
			action, field = "sendVideoNote", "video_note"
		}
		params := map[string]any{"chat_id": node.RoomID, field: file}
		if replyID != "" {
			params["reply_parameters"] = map[string]any{"message_id": telegramAPIMessageID(replyID)}
		}
		if segment.File.Name != "" && action != "sendSticker" && action != "sendVideoNote" {
			params["caption"] = segment.File.Name
		}
		result, err := callMessageAPI(ctx, client, action, node.RoomID, params)
		if err != nil {
			results = append(results, internal.SendResult{Error: err})
		} else {
			results = append(results, result)
		}
	}
	return results, nil
}

// editMessage 编辑已映射消息的文本，失败时回退为新消息。
func editMessage(ctx context.Context, client *Client, api internal.API, node *internal.BridgeNode, event *internal.Event) ([]internal.SendResult, error) {
	target := mappedMessageID(api, event, "telegram")
	if target == "" {
		return sendMessage(ctx, client, nil, node, event)
	}
	text := buildText(event)
	if text == "" {
		return sendMessage(ctx, client, nil, node, event)
	}
	result, err := callMessageAPI(ctx, client, "editMessageText", node.RoomID, map[string]any{
		"chat_id":    node.RoomID,
		"message_id": telegramAPIMessageID(target),
		"text":       text,
	})
	if err != nil {
		return []internal.SendResult{{Error: err}}, nil
	}
	return []internal.SendResult{result}, nil
}

// deleteMessage 删除已映射的消息。
func deleteMessage(ctx context.Context, client *Client, api internal.API, node *internal.BridgeNode, event *internal.Event) ([]internal.SendResult, error) {
	target := mappedMessageID(api, event, "telegram")
	if target == "" {
		return nil, fmt.Errorf("Telegram Revoke Mapping Missing")
	}
	var ok bool
	if err := client.Call(ctx, "deleteMessage", map[string]any{"chat_id": node.RoomID, "message_id": telegramAPIMessageID(target)}, &ok); err != nil {
		return []internal.SendResult{{Error: err}}, nil
	}
	return nil, nil
}

// sendReaction 将事件的回应集合应用到已映射的消息。
func sendReaction(ctx context.Context, client *Client, api internal.API, node *internal.BridgeNode, event *internal.Event) ([]internal.SendResult, error) {
	target := mappedMessageID(api, event, "telegram")
	if target == "" {
		return nil, fmt.Errorf("Telegram Reaction Mapping Missing")
	}
	var reactions []map[string]string
	if set, ok := event.Extra["reaction_set"].([]ReactionType); ok {
		for _, reaction := range set {
			if payload := telegramReactionPayload(reaction); payload != nil {
				reactions = append(reactions, payload)
			}
		}
	} else {
		for _, segment := range event.Segments {
			if segment.Type != internal.SegReaction || segment.Extra["remove"] == true {
				continue
			}
			reactions = append(reactions, map[string]string{"type": "emoji", "emoji": segment.Text})
		}
	}
	var ok bool
	err := client.Call(ctx, "setMessageReaction", map[string]any{"chat_id": node.RoomID, "message_id": telegramAPIMessageID(target), "reaction": reactions}, &ok)
	if err != nil {
		return []internal.SendResult{{Error: err}}, nil
	}
	return nil, nil
}

// telegramReactionPayload 将回应类型转换为 API 载荷。
func telegramReactionPayload(reaction ReactionType) map[string]string {
	if reaction.CustomEmojiID != "" {
		return map[string]string{"type": "custom_emoji", "custom_emoji_id": reaction.CustomEmojiID}
	}
	if reaction.Emoji != "" {
		return map[string]string{"type": "emoji", "emoji": reaction.Emoji}
	}
	if reaction.Type == "paid" {
		return map[string]string{"type": "paid"}
	}
	return nil
}

// mappedMessageID 解析事件映射的目标消息 ID。
func mappedMessageID(api internal.API, event *internal.Event, platform string) string {
	if api == nil || event.RefID == "" {
		return ""
	}
	target, ok := api.FindMapping(event.Platform, event.RefID, platform)
	if !ok && event.Platform == "telegram" {
		target, _ = api.FindMapping(event.Platform, telegramRawMessageID(event.RefID), platform)
	}
	return target
}

// buildText 将事件分段渲染为带发送者前缀的消息文本。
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
			text.WriteString(segment.Text)
			text.WriteByte(' ')
		case internal.SegReaction:
			text.WriteString(segment.Text)
		}
	}
	return text.String()
}

// callMessageAPI 调用消息 API 并校验返回的消息 ID。
func callMessageAPI(ctx context.Context, client *Client, action, roomID string, params map[string]any) (internal.SendResult, error) {
	var response struct {
		MessageID int64 `json:"message_id"`
	}
	if err := client.Call(ctx, action, params, &response); err != nil {
		return internal.SendResult{}, err
	}
	if response.MessageID == 0 {
		return internal.SendResult{}, fmt.Errorf("Telegram %s Message ID Missing", action)
	}
	return internal.SendResult{MsgID: telegramMessageKeyForRoom(roomID, response.MessageID)}, nil
}
