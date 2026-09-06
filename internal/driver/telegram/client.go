package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// User 对应 Telegram Bot API 的用户对象。
type User struct {
	// ID 是用户 ID。
	ID int64 `json:"id"`
	// IsBot 表示机器人账号。
	IsBot bool `json:"is_bot"`
	// FirstName 是名字。
	FirstName string `json:"first_name"`
	// LastName 是姓氏。
	LastName string `json:"last_name"`
	// Username 是公开用户名。
	Username string `json:"username"`
}

// Chat 对应 Telegram Bot API 的聊天对象。
type Chat struct {
	// ID 是聊天 ID。
	ID int64 `json:"id"`
	// Type 是聊天类型：private、group、supergroup 或 channel。
	Type string `json:"type"`
	// Title 是群组或频道标题。
	Title string `json:"title"`
	// Username 是公开用户名。
	Username string `json:"username"`
	// FirstName 是私聊中的名字。
	FirstName string `json:"first_name"`
	// LastName 是私聊中的姓氏。
	LastName string `json:"last_name"`
}

// Entity 对应消息文本实体。
type Entity struct {
	// Type 是实体类型，如 mention 或 text_mention。
	Type string `json:"type"`
	// Offset 是实体的 UTF-16 偏移量。
	Offset int `json:"offset"`
	// Length 是实体的 UTF-16 长度。
	Length int `json:"length"`
	// User 是 text_mention 实体中被提及的用户。
	User *User `json:"user,omitempty"`
}

// PhotoSize 对应一个照片尺寸变体。
type PhotoSize struct {
	// FileID 是用于下载照片的文件 ID。
	FileID string `json:"file_id"`
	// Width 是照片宽度（像素）。
	Width int `json:"width"`
	// Height 是照片高度（像素）。
	Height int `json:"height"`
	// FileSize 是文件大小（字节）。
	FileSize int64 `json:"file_size"`
}

// File 对应 getFile 的结果。
type File struct {
	// FileID 是文件 ID。
	FileID string `json:"file_id"`
	// FileUniqueID 是稳定的文件标识符。
	FileUniqueID string `json:"file_unique_id"`
	// FilePath 是相对下载路径。
	FilePath string `json:"file_path"`
}

// Audio 对应音频文件对象。
type Audio struct {
	// FileID 是文件 ID。
	FileID string `json:"file_id"`
	// Duration 是时长（秒）。
	Duration int `json:"duration"`
	// FileName 是原始文件名。
	FileName string `json:"file_name"`
	// MimeType 是 MIME 类型。
	MimeType string `json:"mime_type"`
	// FileSize 是文件大小（字节）。
	FileSize int64 `json:"file_size"`
}

// Video 对应视频文件对象。
type Video struct {
	// FileID 是文件 ID。
	FileID string `json:"file_id"`
	// Duration 是时长（秒）。
	Duration int `json:"duration"`
	// Width 是宽度（像素）。
	Width int `json:"width"`
	// Height 是高度（像素）。
	Height int `json:"height"`
	// FileName 是原始文件名。
	FileName string `json:"file_name"`
	// MimeType 是 MIME 类型。
	MimeType string `json:"mime_type"`
	// FileSize 是文件大小（字节）。
	FileSize int64 `json:"file_size"`
}

// Document 对应通用文件对象。
type Document struct {
	// FileID 是文件 ID。
	FileID string `json:"file_id"`
	// FileName 是原始文件名。
	FileName string `json:"file_name"`
	// MimeType 是 MIME 类型。
	MimeType string `json:"mime_type"`
	// FileSize 是文件大小（字节）。
	FileSize int64 `json:"file_size"`
}

// Voice 对应语音消息对象。
type Voice struct {
	// FileID 是文件 ID。
	FileID string `json:"file_id"`
	// Duration 是时长（秒）。
	Duration int `json:"duration"`
	// MimeType 是 MIME 类型。
	MimeType string `json:"mime_type"`
	// FileSize 是文件大小（字节）。
	FileSize int64 `json:"file_size"`
}

// Sticker 对应贴纸对象。
type Sticker struct {
	// FileID 是文件 ID。
	FileID string `json:"file_id"`
	// Width 是宽度（像素）。
	Width int `json:"width"`
	// Height 是高度（像素）。
	Height int `json:"height"`
	// IsAnimated 表示动画 TGS 贴纸。
	IsAnimated bool `json:"is_animated"`
	// IsVideo 表示视频 WEBM 贴纸。
	IsVideo bool `json:"is_video"`
	// Emoji 是关联的表情符号。
	Emoji string `json:"emoji"`
	// SetName 是贴纸包名称。
	SetName string `json:"set_name"`
	// FileSize 是文件大小（字节）。
	FileSize int64 `json:"file_size"`
}

// VideoNote 对应圆形视频消息对象。
type VideoNote struct {
	// FileID 是文件 ID。
	FileID string `json:"file_id"`
	// Length 是宽度和高度（像素）。
	Length int `json:"length"`
	// Duration 是时长（秒）。
	Duration int `json:"duration"`
	// FileSize 是文件大小（字节）。
	FileSize int64 `json:"file_size"`
}

// Location 对应位置对象。
type Location struct {
	// Longitude 是经度。
	Longitude float64 `json:"longitude"`
	// Latitude 是纬度。
	Latitude float64 `json:"latitude"`
	// HorizontalAccuracy 是定位精度半径（米）。
	HorizontalAccuracy float64 `json:"horizontal_accuracy"`
	// LivePeriod 是实时位置刷新周期（秒）。
	LivePeriod int `json:"live_period"`
	// Heading 是移动方向（度）。
	Heading int `json:"heading"`
	// ProximityAlertRadius 是接近提醒半径（米）。
	ProximityAlertRadius int `json:"proximity_alert_radius"`
}

// Venue 对应场所对象。
type Venue struct {
	// Location 是场所位置。
	Location Location `json:"location"`
	// Title 是场所名称。
	Title string `json:"title"`
	// Address 是场所地址。
	Address string `json:"address"`
	// FoursquareID 是 Foursquare 场所 ID。
	FoursquareID string `json:"foursquare_id"`
	// FoursquareType 是 Foursquare 场所类型。
	FoursquareType string `json:"foursquare_type"`
	// GooglePlaceID 是 Google Places ID。
	GooglePlaceID string `json:"google_place_id"`
	// GooglePlaceType 是 Google Places 类型。
	GooglePlaceType string `json:"google_place_type"`
}

// Contact 对应联系人对象。
type Contact struct {
	// PhoneNumber 是电话号码。
	PhoneNumber string `json:"phone_number"`
	// FirstName 是名字。
	FirstName string `json:"first_name"`
	// LastName 是姓氏。
	LastName string `json:"last_name"`
	// UserID 是已知的 Telegram 用户 ID。
	UserID int64 `json:"user_id"`
	// VCard 是 vCard 数据。
	VCard string `json:"vcard"`
}

// PollOption 是一个投票选项。
type PollOption struct {
	// Text 是选项文本。
	Text string `json:"text"`
	// VoterCount 是投票人数。
	VoterCount int `json:"voter_count"`
}

// Poll 对应投票对象。
type Poll struct {
	// ID 是投票 ID。
	ID string `json:"id"`
	// Question 是投票问题。
	Question string `json:"question"`
	// Options 列出投票选项。
	Options []PollOption `json:"options"`
	// TotalVoterCount 是投票总人数。
	TotalVoterCount int `json:"total_voter_count"`
	// IsClosed 表示已关闭的投票。
	IsClosed bool `json:"is_closed"`
	// IsAnonymous 表示匿名投票。
	IsAnonymous bool `json:"is_anonymous"`
	// Type 是投票类型：regular 或 quiz。
	Type string `json:"type"`
	// AllowsMultipleAnswers 表示允许多选。
	AllowsMultipleAnswers bool `json:"allows_multiple_answers"`
}

// Dice 对应掷骰子对象。
type Dice struct {
	// Emoji 是骰子表情符号。
	Emoji string `json:"emoji"`
	// Value 是掷出的点数。
	Value int `json:"value"`
}

// Game 对应游戏对象。
type Game struct {
	// Title 是游戏标题。
	Title string `json:"title"`
	// Description 是游戏描述。
	Description string `json:"description"`
	// Photo 列出游戏封面照片。
	Photo []PhotoSize `json:"photo"`
	// Text 是游戏文本。
	Text string `json:"text"`
}

// Message 对应使用中的 Telegram Bot API 消息字段。
type Message struct {
	// MessageID 是聊天内的消息 ID。
	MessageID int64 `json:"message_id"`
	// Date 是发送时间戳（unix 秒）。
	Date int64 `json:"date"`
	// EditDate 是编辑时间戳（unix 秒）。
	EditDate int64 `json:"edit_date"`
	// From 是发送者用户。
	From *User `json:"from"`
	// SenderChat 是匿名发送者的发送聊天。
	SenderChat *Chat `json:"sender_chat"`
	// Chat 是所属聊天。
	Chat Chat `json:"chat"`
	// Text 是文本内容。
	Text string `json:"text"`
	// Caption 是媒体说明。
	Caption string `json:"caption"`
	// Entities 列出文本实体。
	Entities []Entity `json:"entities"`
	// CaptionEntities 列出说明实体。
	CaptionEntities []Entity `json:"caption_entities"`
	// Photo 列出照片尺寸变体。
	Photo []PhotoSize `json:"photo"`
	// Audio 是附加的音频。
	Audio *Audio `json:"audio"`
	// Video 是附加的视频。
	Video *Video `json:"video"`
	// Voice 是附加的语音。
	Voice *Voice `json:"voice"`
	// Document 是附加的文档。
	Document *Document `json:"document"`
	// Animation 是附加的动画。
	Animation *Video `json:"animation"`
	// Sticker 是附加的贴纸。
	Sticker *Sticker `json:"sticker"`
	// VideoNote 是附加的视频消息。
	VideoNote *VideoNote `json:"video_note"`
	// Location 是共享的位置。
	Location *Location `json:"location"`
	// Venue 是共享的场所。
	Venue *Venue `json:"venue"`
	// Contact 是共享的联系人。
	Contact *Contact `json:"contact"`
	// Poll 是附加的投票。
	Poll *Poll `json:"poll"`
	// Dice 是掷骰子。
	Dice *Dice `json:"dice"`
	// Game 是附加的游戏。
	Game *Game `json:"game"`
	// ReplyToMessage 是被回复的消息。
	ReplyToMessage *Message `json:"reply_to_message"`
	// MediaGroupID 将媒体相册消息归为一组。
	MediaGroupID string `json:"media_group_id"`
	// NewChatMembers 列出加入聊天的用户。
	NewChatMembers []User `json:"new_chat_members"`
	// LeftChatMember 是离开聊天的用户。
	LeftChatMember *User `json:"left_chat_member"`
	// NewChatTitle 是新的聊天标题。
	NewChatTitle string `json:"new_chat_title"`
	// NewChatPhoto 是新的聊天头像。
	NewChatPhoto []PhotoSize `json:"new_chat_photo"`
	// DeleteChatPhoto 表示聊天头像已被移除。
	DeleteChatPhoto bool `json:"delete_chat_photo"`
	// GroupCreated 表示群组创建服务消息。
	GroupCreated bool `json:"group_chat_created"`
	// SupergroupCreated 表示超级群组创建服务消息。
	SupergroupCreated bool `json:"supergroup_chat_created"`
	// ChannelCreated 表示频道创建服务消息。
	ChannelCreated bool `json:"channel_chat_created"`
	// MigrateToChatID 是迁移的目标聊天。
	MigrateToChatID int64 `json:"migrate_to_chat_id"`
	// MigrateFromChatID 是迁移的来源聊天。
	MigrateFromChatID int64 `json:"migrate_from_chat_id"`
	// PinnedMessage 是被置顶的消息。
	PinnedMessage *Message `json:"pinned_message"`
	// RawFields 保留所有原始字段以支持额外载荷。
	RawFields map[string]json.RawMessage `json:"-"`
}

// UnmarshalJSON 解码消息并保留未知的原始字段。
func (m *Message) UnmarshalJSON(data []byte) error {
	type messageAlias Message
	var decoded messageAlias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*m = Message(decoded)
	m.RawFields = raw
	return nil
}

// ReactionType 对应表情回应类型对象。
type ReactionType struct {
	// Type 是回应类型：emoji 或 custom_emoji。
	Type string `json:"type"`
	// Emoji 是回应表情符号。
	Emoji string `json:"emoji"`
	// CustomEmojiID 是自定义表情 ID。
	CustomEmojiID string `json:"custom_emoji_id"`
}

// MessageReaction 是 message_reaction 更新的载荷。
type MessageReaction struct {
	// Chat 是所属聊天。
	Chat Chat `json:"chat"`
	// MessageID 是被回应的消息 ID。
	MessageID int64 `json:"message_id"`
	// User 是操作用户。
	User *User `json:"user"`
	// ActorChat 是匿名操作者的操作聊天。
	ActorChat *Chat `json:"actor_chat"`
	// Date 是回应时间戳。
	Date int64 `json:"date"`
	// OldReaction 列出先前的回应。
	OldReaction []ReactionType `json:"old_reaction"`
	// NewReaction 列出当前的回应。
	NewReaction []ReactionType `json:"new_reaction"`
}

// ReactionCount 对应一个聚合回应计数。
type ReactionCount struct {
	// Type 是回应类型。
	Type ReactionType `json:"type"`
	// TotalCount 是聚合计数。
	TotalCount int `json:"total_count"`
}

// MessageReactionCount 是 message_reaction_count 更新的载荷。
type MessageReactionCount struct {
	// Chat 是所属聊天。
	Chat Chat `json:"chat"`
	// MessageID 是被回应的消息 ID。
	MessageID int64 `json:"message_id"`
	// Date 是更新时间戳。
	Date int64 `json:"date"`
	// Reactions 列出回应计数。
	Reactions []ReactionCount `json:"reactions"`
}

// PollAnswer 是 poll_answer 更新的载荷。
type PollAnswer struct {
	// PollID 是投票 ID。
	PollID string `json:"poll_id"`
	// VoterChat 是匿名投票者的投票聊天。
	VoterChat *Chat `json:"voter_chat"`
	// User 是投票用户。
	User *User `json:"user"`
	// OptionIDs 列出所选选项索引。
	OptionIDs []int `json:"option_ids"`
}

// PurchasedPaidMedia 是 purchased_paid_media 更新的载荷。
type PurchasedPaidMedia struct {
	// From 是购买者。
	From User `json:"from"`
	// PaidMediaPayload 是机器人定义的载荷。
	PaidMediaPayload string `json:"paid_media_payload"`
}

// BusinessConnection 是 business_connection 更新的载荷。
type BusinessConnection struct {
	// ID 是连接 ID。
	ID string `json:"id"`
	// User 是业务用户。
	User User `json:"user"`
	// UserChatID 是与业务用户的私聊。
	UserChatID int64 `json:"user_chat_id"`
	// Date 是连接时间戳。
	Date int64 `json:"date"`
	// CanReply 表示机器人可在业务聊天中回复。
	CanReply bool `json:"can_reply"`
	// IsEnabled 表示处于活跃状态的连接。
	IsEnabled bool `json:"is_enabled"`
}

// ChatBoostSource 描述聊天加成的来源。
type ChatBoostSource struct {
	// Source 是加成来源类型。
	Source string `json:"source"`
	// User 是加成用户。
	User *User `json:"user"`
	// GiveawayMessageID 是赠品活动消息 ID。
	GiveawayMessageID int64 `json:"giveaway_message_id"`
	// IsUnclaimed 表示未领取的赠品加成。
	IsUnclaimed bool `json:"is_unclaimed"`
	// PrizeStarCount 是 Telegram Star 奖品数量。
	PrizeStarCount int `json:"prize_star_count"`
}

// ChatBoost 描述一次聊天加成。
type ChatBoost struct {
	// BoostID 是加成 ID。
	BoostID string `json:"boost_id"`
	// AddDate 是开始时间戳。
	AddDate int64 `json:"add_date"`
	// ExpirationDate 是过期时间戳。
	ExpirationDate int64 `json:"expiration_date"`
	// Source 是加成来源。
	Source ChatBoostSource `json:"source"`
}

// ChatBoostUpdated 是 chat_boost 更新的载荷。
type ChatBoostUpdated struct {
	// Chat 是被加成的聊天。
	Chat Chat `json:"chat"`
	// Boost 是加成描述。
	Boost ChatBoost `json:"boost"`
}

// ChatBoostRemoved 是 removed_chat_boost 更新的载荷。
type ChatBoostRemoved struct {
	// Chat 是被加成的聊天。
	Chat Chat `json:"chat"`
	// BoostID 是被移除的加成 ID。
	BoostID string `json:"boost_id"`
	// RemoveDate 是移除时间戳。
	RemoveDate int64 `json:"remove_date"`
	// Source 是加成来源。
	Source ChatBoostSource `json:"source"`
}

// InlineQuery 是 inline_query 更新的载荷。
type InlineQuery struct {
	// ID 是查询 ID。
	ID string `json:"id"`
	// From 是发起查询的用户。
	From User `json:"from"`
	// Query 是查询文本。
	Query string `json:"query"`
	// Offset 是分页偏移量。
	Offset string `json:"offset"`
	// ChatType 是查询发出的聊天类型。
	ChatType string `json:"chat_type"`
}

// ChosenInlineResult 是 chosen_inline_result 更新的载荷。
type ChosenInlineResult struct {
	// ResultID 是所选结果 ID。
	ResultID string `json:"result_id"`
	// From 是选择的用户。
	From User `json:"from"`
	// Query 是原始查询。
	Query string `json:"query"`
	// InlineMessageID 是已发送的内联消息 ID。
	InlineMessageID string `json:"inline_message_id"`
}

// ShippingAddress 对应收货地址对象。
type ShippingAddress struct {
	// CountryCode 是 ISO 国家代码。
	CountryCode string `json:"country_code"`
	// State 是州或省。
	State string `json:"state"`
	// City 是城市。
	City string `json:"city"`
	// StreetLine1 是街道地址第一行。
	StreetLine1 string `json:"street_line1"`
	// StreetLine2 是街道地址第二行。
	StreetLine2 string `json:"street_line2"`
	// PostCode 是邮政编码。
	PostCode string `json:"post_code"`
}

// ShippingQuery 是 shipping_query 更新的载荷。
type ShippingQuery struct {
	// ID 是查询 ID。
	ID string `json:"id"`
	// From 是付款用户。
	From User `json:"from"`
	// InvoicePayload 是账单载荷。
	InvoicePayload string `json:"invoice_payload"`
	// ShippingAddress 是收货地址。
	ShippingAddress ShippingAddress `json:"shipping_address"`
}

// PreCheckoutQuery 是 pre_checkout_query 更新的载荷。
type PreCheckoutQuery struct {
	// ID 是查询 ID。
	ID string `json:"id"`
	// From 是付款用户。
	From User `json:"from"`
	// Currency 是货币代码。
	Currency string `json:"currency"`
	// TotalAmount 是最小货币单位的总金额。
	TotalAmount int64 `json:"total_amount"`
	// InvoicePayload 是账单载荷。
	InvoicePayload string `json:"invoice_payload"`
	// ShippingOptionID 是所选配送选项。
	ShippingOptionID string `json:"shipping_option_id"`
}

// ChatMember 对应聊天成员状态对象。
type ChatMember struct {
	// Status 是成员状态。
	Status string `json:"status"`
	// User 是成员用户。
	User User `json:"user"`
}

// ChatMemberUpdated 描述成员变动。
type ChatMemberUpdated struct {
	// Chat 是受影响的聊天。
	Chat Chat `json:"chat"`
	// From 是操作用户。
	From User `json:"from"`
	// Date 是变动时间戳。
	Date int64 `json:"date"`
	// OldChatMember 是先前的成员状态。
	OldChatMember ChatMember `json:"old_chat_member"`
	// NewChatMember 是新的成员状态。
	NewChatMember ChatMember `json:"new_chat_member"`
}

// ChatJoinRequest 是 chat_join_request 更新的载荷。
type ChatJoinRequest struct {
	// Chat 是申请加入的聊天。
	Chat Chat `json:"chat"`
	// From 是申请用户。
	From User `json:"from"`
	// Date 是申请时间戳。
	Date int64 `json:"date"`
	// Bio 是申请者简介。
	Bio string `json:"bio"`
}

// CallbackQuery 是 callback_query 更新的载荷。
type CallbackQuery struct {
	// ID 是查询 ID。
	ID string `json:"id"`
	// From 是点击用户。
	From User `json:"from"`
	// Message 是携带按钮的消息。
	Message *Message `json:"message"`
	// Data 是按钮载荷。
	Data string `json:"data"`
}

// BusinessMessagesDeleted 是 deleted_business_messages 更新的载荷。
type BusinessMessagesDeleted struct {
	// BusinessConnectionID 是连接 ID。
	BusinessConnectionID string `json:"business_connection_id"`
	// Chat 是受影响的聊天。
	Chat Chat `json:"chat"`
	// MessageIDs 列出被删除的消息 ID。
	MessageIDs []int64 `json:"message_ids"`
}

// Update 对应 Telegram Bot API 的更新信封。
type Update struct {
	// UpdateID 是更新 ID。
	UpdateID int64 `json:"update_id"`
	// Message 携带新消息。
	Message *Message `json:"message"`
	// EditedMessage 携带被编辑的消息。
	EditedMessage *Message `json:"edited_message"`
	// ChannelPost 携带新的频道帖子。
	ChannelPost *Message `json:"channel_post"`
	// EditedChannelPost 携带被编辑的频道帖子。
	EditedChannelPost *Message `json:"edited_channel_post"`
	// BusinessMessage 携带业务聊天消息。
	BusinessMessage *Message `json:"business_message"`
	// EditedBusinessMessage 携带被编辑的业务消息。
	EditedBusinessMessage *Message `json:"edited_business_message"`
	// DeletedBusinessMessages 携带被删除的业务消息。
	DeletedBusinessMessages *BusinessMessagesDeleted `json:"deleted_business_messages"`
	// MessageReaction 携带用户回应变动。
	MessageReaction *MessageReaction `json:"message_reaction"`
	// ReactionCount 携带聚合回应变动。
	ReactionCount *MessageReactionCount `json:"message_reaction_count"`
	// MyChatMember 携带机器人的成员变动。
	MyChatMember *ChatMemberUpdated `json:"my_chat_member"`
	// ChatMember 携带成员状态变动。
	ChatMember *ChatMemberUpdated `json:"chat_member"`
	// ChatJoinRequest 携带入群申请。
	ChatJoinRequest *ChatJoinRequest `json:"chat_join_request"`
	// CallbackQuery 携带按钮回调。
	CallbackQuery *CallbackQuery `json:"callback_query"`
	// Poll 携带投票状态变动。
	Poll *Poll `json:"poll"`
	// PollAnswer 携带投票答案。
	PollAnswer *PollAnswer `json:"poll_answer"`
	// InlineQuery 携带内联查询。
	InlineQuery *InlineQuery `json:"inline_query"`
	// ChosenInlineResult 携带所选内联结果。
	ChosenInlineResult *ChosenInlineResult `json:"chosen_inline_result"`
	// ShippingQuery 携带配送查询。
	ShippingQuery *ShippingQuery `json:"shipping_query"`
	// PreCheckoutQuery 携带预结账查询。
	PreCheckoutQuery *PreCheckoutQuery `json:"pre_checkout_query"`
	// PurchasedPaidMedia 携带付费媒体购买。
	PurchasedPaidMedia *PurchasedPaidMedia `json:"purchased_paid_media"`
	// BusinessConnection 携带业务连接变动。
	BusinessConnection *BusinessConnection `json:"business_connection"`
	// ChatBoost 携带聊天加成变动。
	ChatBoost *ChatBoostUpdated `json:"chat_boost"`
	// RemovedChatBoost 携带被移除的聊天加成。
	RemovedChatBoost *ChatBoostRemoved `json:"removed_chat_boost"`
	// RawFields 保留所有原始字段以支持额外载荷。
	RawFields map[string]json.RawMessage `json:"-"`
}

// UnmarshalJSON 解码更新并保留未知的原始字段。
func (u *Update) UnmarshalJSON(data []byte) error {
	type updateAlias Update
	var decoded updateAlias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*u = Update(decoded)
	u.RawFields = raw
	return nil
}

// pollLocation 记录投票消息所属聊天以便后续更新。
type pollLocation struct {
	// ChatID 是投票消息的聊天 ID。
	ChatID int64
	// MessageID 是投票的消息 ID。
	MessageID int64
}

// apiResponse 是 Bot API 的响应信封。
type apiResponse struct {
	// OK 表示请求成功。
	OK bool `json:"ok"`
	// Result 是响应载荷。
	Result json.RawMessage `json:"result"`
	// Description 是错误描述。
	Description string `json:"description"`
}

// Client 负责 Bot API 的轮询循环和 HTTP 调用。
type Client struct {
	// cfg 是驱动配置。
	cfg *Config
	// http 是带长轮询超时的 HTTP 客户端。
	http *http.Client
	// stop 通知轮询循环退出。
	stop chan struct{}
	// once 确保 Close 只执行一次。
	once sync.Once
	// offset 是下一个 getUpdates 偏移量。
	offset int64
	// onUpdate 接收每个轮询到的更新。
	onUpdate func(*Update)
	// pollRooms 将投票 ID 映射到来源聊天。
	pollRooms sync.Map
	// ctx 是客户端生命周期上下文。
	ctx context.Context
	// cancel 取消客户端生命周期上下文。
	cancel context.CancelFunc
}

// NewClient 构建绑定配置和更新回调的客户端。
func NewClient(c *Config, onUpdate func(*Update)) *Client {
	ctx, cancel := context.WithCancel(context.Background())
	return &Client{cfg: c, http: &http.Client{Timeout: 70 * time.Second}, stop: make(chan struct{}), onUpdate: onUpdate, ctx: ctx, cancel: cancel}
}

// Close 取消客户端上下文并关闭空闲连接。
func (c *Client) Close() {
	c.once.Do(func() {
		c.cancel()
		close(c.stop)
		c.http.CloseIdleConnections()
	})
}

// endpoint 构建 API 方法 URL。
func (c *Client) endpoint(action string) string {
	return fmt.Sprintf("%s/bot%s/%s", strings.TrimRight(c.cfg.APIURL, "/"), c.cfg.Token, action)
}

// Call 调用一个带 JSON 参数的 Bot API 方法。
func (c *Client) Call(ctx context.Context, action string, params any, out any) error {
	callCtx, cancel := context.WithCancel(ctx)
	stopCancel := context.AfterFunc(c.ctx, cancel)
	defer stopCancel()
	defer cancel()
	ctx = callCtx
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(action), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Telegram %s Request Failed: HTTP %d: %s", action, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var result apiResponse
	if err = json.Unmarshal(data, &result); err != nil {
		return err
	}
	if !result.OK {
		return fmt.Errorf("Telegram %s Call Rejected: %s", action, result.Description)
	}
	if out != nil {
		return json.Unmarshal(result.Result, out)
	}
	return nil
}

// ResolveFileURL 将文件 ID 解析为可下载的 URL。
func (c *Client) ResolveFileURL(ctx context.Context, fileID string) string {
	var file File
	if fileID == "" || c.Call(ctx, "getFile", map[string]any{"file_id": fileID}, &file) != nil || file.FilePath == "" {
		return ""
	}
	return fmt.Sprintf("%s/file/bot%s/%s", strings.TrimRight(c.cfg.APIURL, "/"), c.cfg.Token, file.FilePath)
}

// Poll 运行 getUpdates 长轮询循环直到停止。
func (c *Client) Poll(ctx context.Context) {
	allowed := []string{
		"message", "edited_message", "channel_post", "edited_channel_post",
		"business_message", "edited_business_message", "deleted_business_messages",
		"message_reaction", "message_reaction_count", "poll", "poll_answer",
		"my_chat_member", "chat_member", "chat_join_request", "callback_query",
		"inline_query", "chosen_inline_result", "shipping_query", "pre_checkout_query",
		"purchased_paid_media", "business_connection", "chat_boost", "removed_chat_boost",
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.stop:
			return
		default:
		}
		var updates []Update
		err := c.Call(ctx, "getUpdates", map[string]any{"offset": c.offset, "timeout": c.cfg.PollTimeout, "allowed_updates": allowed}, &updates)
		if err != nil {
			slog.Warn("[Telegram]Polling Failed", "err", err)
			select {
			case <-time.After(3 * time.Second):
			case <-ctx.Done():
				return
			case <-c.stop:
				return
			}
			continue
		}
		for i := range updates {
			u := &updates[i]
			if u.UpdateID >= c.offset {
				c.offset = u.UpdateID + 1
			}
			if c.onUpdate != nil {
				c.onUpdate(u)
			}
		}
	}
}

// formatChatID 将数字聊天 ID 格式化为字符串。
func formatChatID(id int64) string { return strconv.FormatInt(id, 10) }
