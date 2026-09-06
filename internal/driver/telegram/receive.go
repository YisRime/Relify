package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"unicode/utf16"

	"Relify/internal"
)

// handleUpdate 将轮询到的更新规范化为事件并提交。
func handleUpdate(ctx context.Context, api internal.API, client *Client, update *Update) {
	if api == nil || update == nil {
		return
	}
	if update.MessageReaction != nil {
		handleReaction(ctx, api, update)
		return
	}
	if update.ReactionCount != nil {
		handleReactionCount(ctx, api, update)
		return
	}
	if update.DeletedBusinessMessages != nil {
		handleDeletedBusinessMessages(ctx, api, update)
		return
	}
	if update.Poll != nil {
		handlePollUpdate(ctx, api, client, update)
		return
	}
	if update.PollAnswer != nil {
		handlePollAnswer(ctx, api, client, update)
		return
	}
	if update.ChatMember != nil || update.MyChatMember != nil || update.ChatJoinRequest != nil ||
		update.CallbackQuery != nil || update.InlineQuery != nil || update.ChosenInlineResult != nil ||
		update.ShippingQuery != nil || update.PreCheckoutQuery != nil || update.PurchasedPaidMedia != nil ||
		update.BusinessConnection != nil || update.ChatBoost != nil || update.RemovedChatBoost != nil {
		handleServiceUpdate(ctx, api, update)
		return
	}
	message, edited := selectMessage(update)
	if message == nil {
		return
	}
	event := &internal.Event{
		ID:       telegramMessageKey(message.Chat.ID, message.MessageID),
		Platform: "telegram",
		RoomID:   formatChatID(message.Chat.ID),
		Time:     unixTime(message.Date),
		Type:     internal.TypeMessage,
		Extra:    internal.Properties{"update_id": update.UpdateID, "chat_type": message.Chat.Type},
	}
	if edited {
		event.Type = internal.TypeEdit
		event.RefID = event.ID
		event.ID = fmt.Sprintf("edit_%s_%d", event.ID, message.EditDate)
		event.Time = unixTime(message.EditDate)
	}
	event.Sender = senderFromUser(message.From)
	if event.Sender == nil {
		event.Sender = senderFromChat(message.SenderChat)
	}
	if !edited && message.ReplyToMessage != nil {
		event.RefID = telegramMessageKey(message.Chat.ID, message.ReplyToMessage.MessageID)
	}
	if client != nil && message.Poll != nil && message.Poll.ID != "" {
		client.pollRooms.Store(message.Poll.ID, pollLocation{ChatID: message.Chat.ID, MessageID: message.MessageID})
	}
	if len(message.NewChatMembers) > 0 {
		event.Type = internal.TypeNotice
		event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: "加入了群聊"})
		event.Extra["new_chat_members"] = message.NewChatMembers
	}
	if message.LeftChatMember != nil {
		event.Type = internal.TypeNotice
		event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: "离开了群聊"})
		event.Extra["left_chat_member"] = message.LeftChatMember
	}
	if message.PinnedMessage != nil {
		event.Type = internal.TypeNotice
		event.RefID = telegramMessageKey(message.Chat.ID, message.PinnedMessage.MessageID)
		event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: "置顶了一条消息"})
	}
	if message.MediaGroupID != "" {
		event.Extra["media_group_id"] = message.MediaGroupID
	}
	appendChatService(message, event)
	text, entities := message.Text, message.Entities
	if text == "" {
		text, entities = message.Caption, message.CaptionEntities
	}
	if text != "" {
		event.Segments = append(event.Segments, parseText(text, entities)...)
	}
	appendMedia(ctx, client, message, event)
	appendStructuredContent(message, event)
	appendExtendedMessageContent(message, event)
	if event.Sender == nil {
		event.Sender = &internal.Sender{ID: "telegram", Name: "Telegram", Type: internal.SenderSystem}
	}
	if event.Type == internal.TypeEdit && len(event.Segments) == 0 {
		event.Type = internal.TypeNotice
	}
	preserveRawUpdate(event, update)
	slog.Debug("[Telegram]Update Normalized", "update_id", update.UpdateID, "type", event.Type)
	api.Receive(ctx, event)
}

// selectMessage 选取更新中携带消息的字段。
func selectMessage(update *Update) (*Message, bool) {
	switch {
	case update.Message != nil:
		return update.Message, false
	case update.EditedMessage != nil:
		return update.EditedMessage, true
	case update.ChannelPost != nil:
		return update.ChannelPost, false
	case update.EditedChannelPost != nil:
		return update.EditedChannelPost, true
	case update.BusinessMessage != nil:
		return update.BusinessMessage, false
	case update.EditedBusinessMessage != nil:
		return update.EditedBusinessMessage, true
	default:
		return nil, false
	}
}

// handleDeletedBusinessMessages 为被删除的业务消息发出撤回事件。
func handleDeletedBusinessMessages(ctx context.Context, api internal.API, update *Update) {
	deleted := update.DeletedBusinessMessages
	for _, messageID := range deleted.MessageIDs {
		refID := telegramMessageKey(deleted.Chat.ID, messageID)
		api.Receive(ctx, &internal.Event{
			ID:       fmt.Sprintf("delete_%s_%d", refID, update.UpdateID),
			Platform: "telegram",
			RoomID:   formatChatID(deleted.Chat.ID),
			Time:     unixTime(0),
			Type:     internal.TypeRevoke,
			RefID:    refID,
			Sender:   &internal.Sender{ID: "telegram", Name: "Telegram Business", Type: internal.SenderSystem},
			Extra:    internal.Properties{"update_id": update.UpdateID, "business_connection_id": deleted.BusinessConnectionID, "telegram_update": update.RawFields},
		})
	}
}

// senderFromUser 由用户对象构建发送者。
func senderFromUser(user *User) *internal.Sender {
	if user == nil {
		return nil
	}
	name := strings.TrimSpace(user.FirstName + " " + user.LastName)
	if name == "" {
		name = user.Username
	}
	if name == "" {
		name = fmt.Sprintf("%d", user.ID)
	}
	typeOfSender := internal.SenderUser
	if user.IsBot {
		typeOfSender = internal.SenderBot
	}
	return &internal.Sender{ID: fmt.Sprintf("%d", user.ID), Name: name, Type: typeOfSender}
}

// senderFromChat 由聊天对象构建发送者。
func senderFromChat(chat *Chat) *internal.Sender {
	if chat == nil {
		return nil
	}
	name := firstNonEmpty(chat.Title, strings.TrimSpace(chat.FirstName+" "+chat.LastName), chat.Username, formatChatID(chat.ID))
	return &internal.Sender{ID: formatChatID(chat.ID), Name: name, Type: internal.SenderSystem}
}

// appendMedia 将附加媒体转换为文件分段。
func appendMedia(ctx context.Context, client *Client, message *Message, event *internal.Event) {
	resolve := func(id string) string {
		if client == nil {
			return ""
		}
		return client.ResolveFileURL(ctx, id)
	}
	append := func(segmentType internal.SegmentType, file *internal.FileInfo, extra internal.Properties) {
		event.Segments = append(event.Segments, internal.Segment{Type: segmentType, File: file, Extra: extra})
	}
	if len(message.Photo) > 0 {
		photo := message.Photo[len(message.Photo)-1]
		append(internal.SegImage, &internal.FileInfo{
			ID:     photo.FileID,
			URL:    resolve(photo.FileID),
			Size:   photo.FileSize,
			Width:  photo.Width,
			Height: photo.Height,
		}, nil)
	}
	if message.Audio != nil {
		media := message.Audio
		append(internal.SegAudio, &internal.FileInfo{
			ID:       media.FileID,
			URL:      resolve(media.FileID),
			Name:     media.FileName,
			MimeType: media.MimeType,
			Size:     media.FileSize,
			Duration: media.Duration,
		}, nil)
	}
	if message.Voice != nil {
		media := message.Voice
		append(internal.SegAudio, &internal.FileInfo{
			ID:       media.FileID,
			URL:      resolve(media.FileID),
			MimeType: media.MimeType,
			Size:     media.FileSize,
			Duration: media.Duration,
		}, internal.Properties{"telegram_media": "voice"})
	}
	if message.Video != nil {
		media := message.Video
		append(internal.SegVideo, &internal.FileInfo{
			ID:       media.FileID,
			URL:      resolve(media.FileID),
			Name:     media.FileName,
			MimeType: media.MimeType,
			Size:     media.FileSize,
			Duration: media.Duration,
			Width:    media.Width,
			Height:   media.Height,
		}, nil)
	}
	if message.Animation != nil {
		media := message.Animation
		append(internal.SegVideo, &internal.FileInfo{
			ID:       media.FileID,
			URL:      resolve(media.FileID),
			Name:     media.FileName,
			MimeType: media.MimeType,
			Size:     media.FileSize,
			Duration: media.Duration,
			Width:    media.Width,
			Height:   media.Height,
		}, internal.Properties{"telegram_media": "animation"})
	}
	if message.Document != nil {
		media := message.Document
		append(internal.SegFile, &internal.FileInfo{
			ID:       media.FileID,
			URL:      resolve(media.FileID),
			Name:     media.FileName,
			MimeType: media.MimeType,
			Size:     media.FileSize,
		}, nil)
	}
	if message.Sticker != nil {
		media := message.Sticker
		segmentType := internal.SegImage
		mimeType := "image/webp"
		if media.IsAnimated {
			segmentType = internal.SegFile
			mimeType = "application/x-tgsticker"
		} else if media.IsVideo {
			segmentType = internal.SegVideo
			mimeType = "video/webm"
		}
		append(segmentType, &internal.FileInfo{
			ID:       media.FileID,
			URL:      resolve(media.FileID),
			Name:     media.SetName,
			MimeType: mimeType,
			Size:     media.FileSize,
			Width:    media.Width,
			Height:   media.Height,
		}, internal.Properties{"telegram_media": "sticker", "emoji": media.Emoji, "animated": media.IsAnimated, "video": media.IsVideo})
	}
	if message.VideoNote != nil {
		media := message.VideoNote
		append(internal.SegVideo, &internal.FileInfo{
			ID:       media.FileID,
			URL:      resolve(media.FileID),
			MimeType: "video/mp4",
			Size:     media.FileSize,
			Duration: media.Duration,
			Width:    media.Length,
			Height:   media.Length,
		}, internal.Properties{"telegram_media": "video_note"})
	}
}

// appendStructuredContent 转换位置、联系人、投票、骰子和游戏内容。
func appendStructuredContent(message *Message, event *internal.Event) {
	if message.Venue != nil {
		venue := message.Venue
		text := fmt.Sprintf("[场所] %s - %s (%.6f, %.6f)", venue.Title, venue.Address, venue.Location.Latitude, venue.Location.Longitude)
		event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: text})
		event.Extra["venue"] = venue
	} else if message.Location != nil {
		location := message.Location
		event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: fmt.Sprintf("[位置] %.6f, %.6f", location.Latitude, location.Longitude)})
		event.Extra["location"] = location
	}
	if message.Contact != nil {
		contact := message.Contact
		name := strings.TrimSpace(contact.FirstName + " " + contact.LastName)
		event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: fmt.Sprintf("[联系人] %s %s", name, contact.PhoneNumber)})
		event.Extra["contact"] = contact
	}
	if message.Poll != nil {
		appendPollContent(message.Poll, event)
	}
	if message.Dice != nil {
		dice := message.Dice
		event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: fmt.Sprintf("[骰子] %s %d", dice.Emoji, dice.Value)})
		event.Extra["dice"] = dice
	}
	if message.Game != nil {
		game := message.Game
		event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: fmt.Sprintf("[游戏] %s - %s", game.Title, game.Description)})
		event.Extra["game"] = game
	}
}

// appendPollContent 将投票渲染为文本分段。
func appendPollContent(poll *Poll, event *internal.Event) {
	if poll == nil || event == nil {
		return
	}
	var options []string
	for _, option := range poll.Options {
		options = append(options, fmt.Sprintf("%s (%d)", option.Text, option.VoterCount))
	}
	event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: fmt.Sprintf("[投票] %s\n%s", poll.Question, strings.Join(options, "\n"))})
	event.Extra["poll"] = poll
}

// knownTelegramMessageFields 列出由专用代码路径处理的消息字段。
var knownTelegramMessageFields = map[string]struct{}{
	"message_id": {}, "date": {}, "edit_date": {}, "from": {}, "sender_chat": {}, "chat": {},
	"text": {}, "caption": {}, "entities": {}, "caption_entities": {}, "photo": {}, "audio": {},
	"video": {}, "voice": {}, "document": {}, "animation": {}, "sticker": {}, "video_note": {},
	"location": {}, "venue": {}, "contact": {}, "poll": {}, "dice": {}, "game": {},
	"reply_to_message": {}, "media_group_id": {}, "new_chat_members": {}, "left_chat_member": {},
	"new_chat_title": {}, "new_chat_photo": {}, "delete_chat_photo": {}, "group_chat_created": {},
	"supergroup_chat_created": {}, "channel_chat_created": {}, "migrate_to_chat_id": {},
	"migrate_from_chat_id": {}, "pinned_message": {},
}

// telegramExtendedMessageLabels 将已知但未建模的消息字段渲染为通知文本。
var telegramExtendedMessageLabels = map[string]string{
	"paid_media":                      "付费媒体",
	"paid_media_purchased":            "付费媒体已购买",
	"invoice":                         "账单",
	"successful_payment":              "付款成功",
	"refunded_payment":                "付款已退款",
	"forum_topic_created":             "论坛主题已创建",
	"forum_topic_closed":              "论坛主题已关闭",
	"forum_topic_reopened":            "论坛主题已重新打开",
	"forum_topic_edited":              "论坛主题已编辑",
	"general_forum_topic_hidden":      "常规主题已隐藏",
	"general_forum_topic_unhidden":    "常规主题已取消隐藏",
	"giveaway_created":                "赠品活动已创建",
	"giveaway":                        "赠品活动",
	"giveaway_winners":                "赠品获奖结果",
	"giveaway_completed":              "赠品活动已结束",
	"video_chat_scheduled":            "视频聊天已安排",
	"video_chat_started":              "视频聊天已开始",
	"video_chat_ended":                "视频聊天已结束",
	"video_chat_participants_invited": "已邀请视频聊天参与者",
	"proximity_alert_triggered":       "接近提醒已触发",
	"web_app_data":                    "Web App 数据",
	"write_access_allowed":            "已允许写入访问",
	"users_shared":                    "已分享用户",
	"chat_shared":                     "已分享聊天",
	"boost_added":                     "群聊获得了加成",
	"chat_background_set":             "聊天背景已设置",
	"checklist":                       "清单",
	"checklist_tasks_done":            "清单任务状态已更新",
	"checklist_tasks_added":           "清单任务已添加",
	"direct_message_price_changed":    "私信价格已变更",
	"suggested_post_approved":         "建议帖子已批准",
	"suggested_post_approval_failed":  "建议帖子批准失败",
	"suggested_post_declined":         "建议帖子已拒绝",
	"suggested_post_paid":             "建议帖子已付款",
	"suggested_post_refunded":         "建议帖子已退款",
	"connected_website":               "网站已连接",
	"passport_data":                   "Passport 数据",
}

// appendExtendedMessageContent 保留未建模的字段并将其归纳为一条通知。
func appendExtendedMessageContent(message *Message, event *internal.Event) {
	if len(message.RawFields) == 0 {
		return
	}
	extra := make(map[string]json.RawMessage)
	var labels []string
	for key, value := range message.RawFields {
		if _, known := knownTelegramMessageFields[key]; known {
			continue
		}
		copyValue := append(json.RawMessage(nil), value...)
		extra[key] = copyValue
		label, labeled := telegramExtendedMessageLabels[key]
		raw := strings.TrimSpace(string(value))
		if labeled && raw != "" && raw != "null" && raw != "false" && raw != "{}" && raw != "[]" {
			labels = append(labels, label)
		}
	}
	if len(extra) > 0 {
		event.Extra["telegram_fields"] = extra
	}
	if len(labels) > 0 {
		event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: "[Telegram] " + strings.Join(labels, ", ")})
	}
}

// appendChatService 将群组服务消息转换为通知文本。
func appendChatService(message *Message, event *internal.Event) {
	var text string
	switch {
	case message.NewChatTitle != "":
		text = "群名称变更为: " + message.NewChatTitle
	case len(message.NewChatPhoto) > 0:
		text = "更新了群头像"
	case message.DeleteChatPhoto:
		text = "删除了群头像"
	case message.GroupCreated:
		text = "创建了群聊"
	case message.SupergroupCreated:
		text = "创建了超级群组"
	case message.ChannelCreated:
		text = "创建了频道"
	case message.MigrateToChatID != 0:
		text = fmt.Sprintf("群聊迁移至 %d", message.MigrateToChatID)
	case message.MigrateFromChatID != 0:
		text = fmt.Sprintf("群聊由 %d 迁移", message.MigrateFromChatID)
	}
	if text != "" {
		event.Type = internal.TypeNotice
		event.Segments = append(event.Segments, internal.Segment{Type: internal.SegText, Text: text})
	}
}

// handleReaction 将用户回应变动规范化为回应事件。
func handleReaction(ctx context.Context, api internal.API, update *Update) {
	reaction := update.MessageReaction
	refID := telegramMessageKey(reaction.Chat.ID, reaction.MessageID)
	sender := senderFromUser(reaction.User)
	if sender == nil {
		sender = senderFromChat(reaction.ActorChat)
	}
	event := &internal.Event{
		ID:       fmt.Sprintf("reaction_%s_%d", refID, update.UpdateID),
		Platform: "telegram",
		RoomID:   formatChatID(reaction.Chat.ID),
		Time:     unixTime(reaction.Date),
		Type:     internal.TypeReaction,
		RefID:    refID,
		Sender:   sender,
		Extra:    internal.Properties{"update_id": update.UpdateID, "reaction_set": reaction.NewReaction},
	}
	preserveRawUpdate(event, update)
	old := make(map[string]bool)
	for _, item := range reaction.OldReaction {
		old[reactionText(item)] = true
	}
	for _, item := range reaction.NewReaction {
		text := reactionText(item)
		if !old[text] {
			event.Segments = append(event.Segments, internal.Segment{Type: internal.SegReaction, Text: text})
		}
		delete(old, text)
	}
	for text := range old {
		event.Segments = append(event.Segments, internal.Segment{Type: internal.SegReaction, Text: text, Extra: internal.Properties{"remove": true}})
	}
	if len(event.Segments) > 0 {
		api.Receive(ctx, event)
	}
}

// handleReactionCount 将聚合回应变动规范化为一条通知。
func handleReactionCount(ctx context.Context, api internal.API, update *Update) {
	reaction := update.ReactionCount
	refID := telegramMessageKey(reaction.Chat.ID, reaction.MessageID)
	event := &internal.Event{
		ID:       fmt.Sprintf("reaction_count_%s_%d", refID, update.UpdateID),
		Platform: "telegram",
		RoomID:   formatChatID(reaction.Chat.ID),
		Time:     unixTime(reaction.Date),
		Type:     internal.TypeNotice,
		RefID:    refID,
		Sender:   &internal.Sender{ID: "telegram", Name: "Telegram", Type: internal.SenderSystem},
		Extra:    internal.Properties{"update_id": update.UpdateID, "aggregate": true},
	}
	preserveRawUpdate(event, update)
	var summary []string
	for _, item := range reaction.Reactions {
		text := reactionText(item.Type)
		summary = append(summary, fmt.Sprintf("%s ×%d", text, item.TotalCount))
		event.Segments = append(event.Segments, internal.Segment{Type: internal.SegReaction, Text: text, Extra: internal.Properties{"count": item.TotalCount}})
	}
	if len(summary) > 0 {
		event.Segments = append([]internal.Segment{{Type: internal.SegText, Text: "表情回应: " + strings.Join(summary, ", ")}}, event.Segments...)
	}
	api.Receive(ctx, event)
}

// handlePollAnswer 将投票答案规范化为一条经投票缓存路由的通知。
func handlePollAnswer(ctx context.Context, api internal.API, client *Client, update *Update) {
	answer := update.PollAnswer
	if client == nil || answer == nil {
		return
	}
	roomID, refID, ok := client.pollTarget(answer.PollID)
	if !ok {
		return
	}
	sender := senderFromUser(answer.User)
	if sender == nil {
		sender = senderFromChat(answer.VoterChat)
	}
	event := &internal.Event{
		ID:       fmt.Sprintf("poll_answer_%s_%d", answer.PollID, update.UpdateID),
		Platform: "telegram",
		RoomID:   roomID,
		Time:     unixTime(0),
		Type:     internal.TypeNotice,
		RefID:    refID,
		Sender:   sender,
		Segments: []internal.Segment{{Type: internal.SegText, Text: fmt.Sprintf("投票选择: %v", answer.OptionIDs)}},
		Extra:    internal.Properties{"update_id": update.UpdateID, "poll_id": answer.PollID, "option_ids": answer.OptionIDs},
	}
	preserveRawUpdate(event, update)
	api.Receive(ctx, event)
}

// handlePollUpdate 将投票状态变动规范化为一条经投票缓存路由的通知。
func handlePollUpdate(ctx context.Context, api internal.API, client *Client, update *Update) {
	poll := update.Poll
	if client == nil || poll == nil {
		return
	}
	roomID, refID, ok := client.pollTarget(poll.ID)
	if !ok {
		return
	}
	event := &internal.Event{
		ID:       fmt.Sprintf("poll_%s_%d", poll.ID, update.UpdateID),
		Platform: "telegram",
		RoomID:   roomID,
		Time:     unixTime(0),
		Type:     internal.TypeNotice,
		RefID:    refID,
		Sender:   &internal.Sender{ID: "telegram", Name: "Telegram", Type: internal.SenderSystem},
		Extra:    internal.Properties{"update_id": update.UpdateID, "poll": poll},
	}
	appendPollContent(poll, event)
	preserveRawUpdate(event, update)
	api.Receive(ctx, event)
}

// pollTarget 解析投票 ID 对应的房间和引用。
func (c *Client) pollTarget(pollID string) (roomID, refID string, ok bool) {
	if c == nil {
		return "", "", false
	}
	if value, found := c.pollRooms.Load(pollID); found {
		location, valid := value.(pollLocation)
		if valid {
			return formatChatID(location.ChatID), telegramMessageKey(location.ChatID, location.MessageID), true
		}
	}
	if c.cfg != nil && c.cfg.HubChat != "" {
		return c.cfg.HubChat, pollID, true
	}
	return "", "", false
}

// reactionText 将回应类型渲染为表情符号或自定义表情 ID。
func reactionText(reaction ReactionType) string {
	if reaction.Emoji != "" {
		return reaction.Emoji
	}
	if reaction.CustomEmojiID != "" {
		return reaction.CustomEmojiID
	}
	return reaction.Type
}

// handleServiceUpdate 将成员、回调、内联和商务更新规范化。
func handleServiceUpdate(ctx context.Context, api internal.API, update *Update) {
	event := &internal.Event{
		ID:       fmt.Sprintf("service_%d", update.UpdateID),
		Platform: "telegram",
		Type:     internal.TypeNotice,
		Time:     unixTime(0),
		Extra:    internal.Properties{"update_id": update.UpdateID},
	}
	preserveRawUpdate(event, update)
	var text string
	switch {
	case update.ChatJoinRequest != nil:
		r := update.ChatJoinRequest
		event.RoomID = formatChatID(r.Chat.ID)
		event.Time = unixTime(r.Date)
		event.Sender = senderFromUser(&r.From)
		text = "请求加入群聊"
		event.Extra["bio"] = r.Bio
	case update.ChatMember != nil || update.MyChatMember != nil:
		r := update.ChatMember
		if r == nil {
			r = update.MyChatMember
		}
		event.RoomID = formatChatID(r.Chat.ID)
		event.Time = unixTime(r.Date)
		event.Sender = senderFromUser(&r.From)
		text = fmt.Sprintf("成员状态变更: %s -> %s", r.OldChatMember.Status, r.NewChatMember.Status)
		event.Extra["member_id"] = r.NewChatMember.User.ID
	case update.CallbackQuery != nil:
		r := update.CallbackQuery
		event.ID = r.ID
		if r.Message != nil {
			event.RoomID = formatChatID(r.Message.Chat.ID)
		} else {
			event.RoomID = formatChatID(r.From.ID)
		}
		event.Sender = senderFromUser(&r.From)
		text = "回调: " + r.Data
		event.Extra["callback_data"] = r.Data
	case update.InlineQuery != nil:
		r := update.InlineQuery
		event.ID = r.ID
		event.RoomID = formatChatID(r.From.ID)
		event.Sender = senderFromUser(&r.From)
		text = "内联查询: " + r.Query
		event.Extra["query"] = r.Query
		event.Extra["chat_type"] = r.ChatType
	case update.ChosenInlineResult != nil:
		r := update.ChosenInlineResult
		event.ID = fmt.Sprintf("inline_result_%s_%d", r.ResultID, update.UpdateID)
		event.RoomID = formatChatID(r.From.ID)
		event.Sender = senderFromUser(&r.From)
		text = "选择了内联结果: " + r.ResultID
		event.Extra["query"] = r.Query
		event.Extra["inline_message_id"] = r.InlineMessageID
	case update.ShippingQuery != nil:
		r := update.ShippingQuery
		event.ID = r.ID
		event.RoomID = formatChatID(r.From.ID)
		event.Sender = senderFromUser(&r.From)
		text = "收到配送地址确认请求"
		event.Extra["invoice_payload"] = r.InvoicePayload
		event.Extra["shipping_address"] = r.ShippingAddress
	case update.PreCheckoutQuery != nil:
		r := update.PreCheckoutQuery
		event.ID = r.ID
		event.RoomID = formatChatID(r.From.ID)
		event.Sender = senderFromUser(&r.From)
		text = fmt.Sprintf("收到付款确认请求: %s %d", r.Currency, r.TotalAmount)
		event.Extra["invoice_payload"] = r.InvoicePayload
		event.Extra["shipping_option_id"] = r.ShippingOptionID
	case update.PurchasedPaidMedia != nil:
		r := update.PurchasedPaidMedia
		event.ID = fmt.Sprintf("paid_media_%d", update.UpdateID)
		event.RoomID = formatChatID(r.From.ID)
		event.Sender = senderFromUser(&r.From)
		text = "购买了付费媒体"
		event.Extra["paid_media_payload"] = r.PaidMediaPayload
	case update.BusinessConnection != nil:
		r := update.BusinessConnection
		event.ID = r.ID
		event.RoomID = formatChatID(r.UserChatID)
		event.Time = unixTime(r.Date)
		event.Sender = senderFromUser(&r.User)
		text = "商业连接已停用"
		if r.IsEnabled {
			text = "商业连接已启用"
		}
		event.Extra["can_reply"] = r.CanReply
		event.Extra["is_enabled"] = r.IsEnabled
	case update.ChatBoost != nil:
		r := update.ChatBoost
		event.ID = r.Boost.BoostID
		event.RoomID = formatChatID(r.Chat.ID)
		event.Time = unixTime(r.Boost.AddDate)
		event.Sender = senderFromUser(r.Boost.Source.User)
		text = "群聊获得了加成"
		event.Extra["boost_source"] = r.Boost.Source.Source
		event.Extra["expiration_date"] = r.Boost.ExpirationDate
	case update.RemovedChatBoost != nil:
		r := update.RemovedChatBoost
		event.ID = fmt.Sprintf("removed_boost_%s_%d", r.BoostID, update.UpdateID)
		event.RoomID = formatChatID(r.Chat.ID)
		event.Time = unixTime(r.RemoveDate)
		event.Sender = senderFromUser(r.Source.User)
		text = "群聊加成已移除"
		event.Extra["boost_id"] = r.BoostID
		event.Extra["boost_source"] = r.Source.Source
	}
	if event.RoomID == "" {
		return
	}
	if event.Sender == nil {
		event.Sender = &internal.Sender{ID: "telegram", Name: "Telegram", Type: internal.SenderSystem}
	}
	event.Segments = []internal.Segment{{Type: internal.SegText, Text: text}}
	api.Receive(ctx, event)
}

// parseText 使用 UTF-16 偏移量将文本拆分为文本和提及分段。
func parseText(text string, entities []Entity) []internal.Segment {
	mentions := make([]Entity, 0, len(entities))
	for _, entity := range entities {
		if entity.Type == "mention" || entity.Type == "text_mention" {
			mentions = append(mentions, entity)
		}
	}
	if len(mentions) == 0 {
		return []internal.Segment{{Type: internal.SegText, Text: text}}
	}
	sort.SliceStable(mentions, func(i, j int) bool { return mentions[i].Offset < mentions[j].Offset })
	encoded := utf16.Encode([]rune(text))
	var result []internal.Segment
	position := 0
	for _, entity := range mentions {
		end := entity.Offset + entity.Length
		if entity.Offset < position || entity.Offset < 0 || end > len(encoded) {
			continue
		}
		if entity.Offset > position {
			result = append(result, internal.Segment{Type: internal.SegText, Text: string(utf16.Decode(encoded[position:entity.Offset]))})
		}
		value := string(utf16.Decode(encoded[entity.Offset:end]))
		if entity.Type == "mention" || entity.Type == "text_mention" {
			userID := ""
			if entity.User != nil {
				userID = fmt.Sprintf("%d", entity.User.ID)
			}
			result = append(result, internal.Segment{Type: internal.SegMention, ID: userID, Text: value})
		} else {
			result = append(result, internal.Segment{Type: internal.SegText, Text: value})
		}
		position = end
	}
	if position < len(encoded) {
		result = append(result, internal.Segment{Type: internal.SegText, Text: string(utf16.Decode(encoded[position:]))})
	}
	return result
}

// preserveRawUpdate 将原始更新载荷存入事件附加字段。
func preserveRawUpdate(event *internal.Event, update *Update) {
	if event == nil || update == nil || len(update.RawFields) == 0 {
		return
	}
	if event.Extra == nil {
		event.Extra = make(internal.Properties)
	}
	event.Extra["telegram_update"] = update.RawFields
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
