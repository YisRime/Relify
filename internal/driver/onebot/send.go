package onebot

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"

	"Relify/internal"
)

// idPattern 从 ID 中提取至少五位的候选 QQ 号。
var idPattern = regexp.MustCompile(`\d{5,}`)

// sendEvent 按事件类型将事件路由到对应的发送路径。
func sendEvent(ctx context.Context, cli *Client, api internal.API, node *internal.BridgeNode, evt *internal.Event) ([]internal.SendResult, error) {
	slog.Debug("[OneBot]Event Dispatching", "type", evt.Type, "room", node.RoomID)

	switch evt.Type {
	case internal.TypeMessage:
		return pushMessage(ctx, cli, api, node, evt)
	case internal.TypeRevoke:
		return pushRevoke(ctx, cli, api, evt)
	case internal.TypeEdit:
		return pushEdit(ctx, cli, api, node, evt)
	case internal.TypeNotice:
		return pushNotice(ctx, cli, node, evt)
	case internal.TypeReaction:
		return pushReaction(ctx, cli, api, node, evt)
	default:
		return nil, nil
	}
}

// pushNotice 将通知事件作为普通消息发送。
func pushNotice(ctx context.Context, cli *Client, node *internal.BridgeNode, evt *internal.Event) ([]internal.SendResult, error) {
	return pushMessage(ctx, cli, nil, node, evt)
}

// pushReaction 设置或取消消息表情点赞，群聊场景带回退动作。
func pushReaction(ctx context.Context, cli *Client, api internal.API, node *internal.BridgeNode, evt *internal.Event) ([]internal.SendResult, error) {
	if evt.RefID == "" {
		return nil, fmt.Errorf("Reaction RefID Missing")
	}
	target := evt.RefID
	if api != nil {
		if mapped, ok := api.FindMapping(evt.Platform, evt.RefID, "onebot"); ok {
			target = mapped
		}
	}
	for _, seg := range evt.Segments {
		if seg.Type != internal.SegReaction {
			continue
		}
		isSet := seg.Extra["remove"] != true
		_, primaryErr := cli.Call(ctx, "set_msg_emoji_like", map[string]any{"message_id": target, "emoji_id": seg.Text, "set": isSet})
		if primaryErr == nil {
			continue
		}
		if strings.HasPrefix(node.RoomID, "p:") {
			return []internal.SendResult{{Error: primaryErr}}, nil
		}
		groupID, err := strconv.ParseInt(node.RoomID, 10, 64)
		if err != nil {
			return []internal.SendResult{{Error: primaryErr}}, nil
		}
		_, fallbackErr := cli.Call(ctx, "set_group_reaction", map[string]any{
			"group_id":   groupID,
			"message_id": target,
			"code":       seg.Text,
			"is_set":     isSet,
		})
		if fallbackErr != nil {
			return []internal.SendResult{{Error: fmt.Errorf("Message Reaction Setting Failed: %v; %w", primaryErr, fallbackErr)}}, nil
		}
	}
	return nil, nil
}

// pushMessage 将消息段渲染为 OneBot 消息数组并发送。
func pushMessage(ctx context.Context, cli *Client, api internal.API, node *internal.BridgeNode, evt *internal.Event) ([]internal.SendResult, error) {
	isPrivate := strings.HasPrefix(node.RoomID, "p:")
	targetIDStr := strings.TrimPrefix(node.RoomID, "p:")
	targetID, err := strconv.ParseInt(targetIDStr, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("Room ID Parsing Failed: %s", node.RoomID)
	}
	var segments []map[string]any
	if evt.RefID != "" && api != nil {
		if mappedID, ok := api.FindMapping(evt.Platform, evt.RefID, "onebot"); ok {
			segments = append(segments, map[string]any{
				"type": "reply",
				"data": map[string]string{"id": mappedID},
			})
		}
	}
	if evt.Sender != nil && evt.Sender.Name != "" {
		segments = append(segments, map[string]any{
			"type": "text",
			"data": map[string]string{"text": fmt.Sprintf("[%s] ", evt.Sender.Name)},
		})
	}
	for _, s := range evt.Segments {
		if seg := convertSegmentForPlatform(s, evt.Platform); seg != nil {
			segments = append(segments, seg)
		}
	}
	if len(segments) == 0 {
		return nil, nil
	}
	action := "send_group_msg"
	params := map[string]any{"group_id": targetID, "message": segments}
	if isPrivate {
		action = "send_private_msg"
		params = map[string]any{"user_id": targetID, "message": segments}
	}
	resp, err := cli.Call(ctx, action, params)
	if err != nil {
		return []internal.SendResult{{Error: err}}, nil
	}
	var res struct {
		Data struct {
			MsgID any `json:"message_id"`
		} `json:"data"`
	}
	if json.Unmarshal(resp, &res) != nil {
		return []internal.SendResult{{Error: fmt.Errorf("Response Unmarshaling Failed")}}, nil
	}
	msgID := fmt.Sprintf("%v", res.Data.MsgID)
	if msgID == "" || msgID == "0" || msgID == "<nil>" {
		return []internal.SendResult{{Error: fmt.Errorf("API MsgID Returning Failed")}}, nil
	}
	return []internal.SendResult{{MsgID: msgID}}, nil
}

// pushRevoke 撤回映射后的消息。
func pushRevoke(ctx context.Context, cli *Client, api internal.API, evt *internal.Event) ([]internal.SendResult, error) {
	if evt.RefID == "" {
		return nil, fmt.Errorf("Revoke RefID Missing")
	}
	targetMsgID, ok := api.FindMapping(evt.Platform, evt.RefID, "onebot")
	if !ok {
		return nil, fmt.Errorf("Revoke Mapping Not Found")
	}
	idInt, _ := strconv.ParseInt(targetMsgID, 10, 64)
	_, err := cli.Call(ctx, "delete_msg", map[string]any{"message_id": idInt})
	if err != nil {
		return []internal.SendResult{{Error: err}}, nil
	}
	return nil, nil
}

// pushEdit 在可能时撤回旧消息并重发新内容。
func pushEdit(ctx context.Context, cli *Client, api internal.API, node *internal.BridgeNode, evt *internal.Event) ([]internal.SendResult, error) {
	if evt.RefID == "" {
		return nil, fmt.Errorf("Edit RefID Missing")
	}
	mappedID, ok := api.FindMapping(evt.Platform, evt.RefID, "onebot")
	successRevoke := false
	if ok {
		idInt, _ := strconv.ParseInt(mappedID, 10, 64)
		if _, err := cli.Call(ctx, "delete_msg", map[string]any{"message_id": idInt}); err == nil {
			successRevoke = true
		}
	}
	if successRevoke {
		evt.RefID = ""
	}
	return pushMessage(ctx, cli, api, node, evt)
}

// convertSegmentForPlatform 将单个消息段转换为 OneBot 消息段映射。
func convertSegmentForPlatform(s internal.Segment, sourcePlatform string) map[string]any {
	if sourcePlatform == "onebot" {
		if kind, ok := s.Extra["onebot_type"].(string); ok && kind != "" {
			if data, ok := s.Extra["onebot_data"].(map[string]any); ok {
				return map[string]any{"type": kind, "data": data}
			}
		}
	}
	switch s.Type {
	case internal.SegText:
		if s.Text == "" {
			return nil
		}
		return map[string]any{
			"type": "text",
			"data": map[string]string{"text": s.Text},
		}
	case internal.SegImage:
		val := ""
		if s.File != nil {
			if s.File.URL != "" {
				val = s.File.URL
			} else if s.File.ID != "" {
				val = s.File.ID
			}
		}
		if val != "" {
			return map[string]any{
				"type": "image",
				"data": map[string]string{"file": val},
			}
		}
	case internal.SegAudio:
		val := ""
		if s.File != nil {
			if s.File.URL != "" {
				val = s.File.URL
			} else if s.File.ID != "" {
				val = s.File.ID
			}
		}
		if val != "" {
			return map[string]any{
				"type": "record",
				"data": map[string]string{"file": val},
			}
		}
	case internal.SegVideo:
		val := ""
		if s.File != nil {
			if s.File.URL != "" {
				val = s.File.URL
			} else if s.File.ID != "" {
				val = s.File.ID
			}
		}
		if val != "" {
			return map[string]any{
				"type": "video",
				"data": map[string]string{"file": val},
			}
		}
	case internal.SegFile:
		if s.File != nil && s.File.URL != "" {
			data := map[string]string{
				"file": s.File.URL,
			}
			if s.File.Name != "" {
				data["name"] = s.File.Name
			}
			return map[string]any{
				"type": "file",
				"data": data,
			}
		}
	case internal.SegMention:
		if s.ID == "all" || s.Text == "@room" {
			return map[string]any{
				"type": "at",
				"data": map[string]string{"qq": "all"},
			}
		}
		matches := idPattern.FindStringSubmatch(s.ID)
		if len(matches) > 0 {
			return map[string]any{
				"type": "at",
				"data": map[string]string{"qq": matches[0]},
			}
		}
		return map[string]any{
			"type": "text",
			"data": map[string]string{"text": "@" + s.Text + " "},
		}
	}
	return nil
}
