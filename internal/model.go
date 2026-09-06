package internal

import (
	"context"
	"time"
)

// EventType 标识跨平台事件的业务类别。
type EventType string

const (
	// TypeMessage 表示携带文本、媒体或回复分段的普通消息事件。
	TypeMessage EventType = "message"
	// TypeNotice 表示系统通知，如成员变动或置顶。
	TypeNotice EventType = "notice"
	// TypeRevoke 表示消息撤回；RefID 指向被撤回的消息。
	TypeRevoke EventType = "revoke"
	// TypeEdit 表示消息编辑；RefID 指向被编辑的消息。
	TypeEdit EventType = "edit"
	// TypeReaction 表示表情回应；RefID 指向被回应的消息。
	TypeReaction EventType = "reaction"
)

// SegmentType 标识单个内容分段的类型。
type SegmentType string

const (
	// SegText 表示纯文本分段。
	SegText SegmentType = "text"
	// SegImage 表示图片分段。
	SegImage SegmentType = "image"
	// SegAudio 表示音频或语音分段。
	SegAudio SegmentType = "audio"
	// SegVideo 表示视频分段。
	SegVideo SegmentType = "video"
	// SegFile 表示通用文件分段。
	SegFile SegmentType = "file"
	// SegMention 表示 @提及 分段。
	SegMention SegmentType = "mention"
	// SegReaction 表示表情回应分段。
	SegReaction SegmentType = "reaction"
)

// SenderType 标识触发事件的实体类别。
type SenderType string

const (
	// SenderUser 表示普通人类用户。
	SenderUser SenderType = "user"
	// SenderBot 表示机器人或自动化账号。
	SenderBot SenderType = "bot"
	// SenderSystem 表示平台系统本身。
	SenderSystem SenderType = "system"
)

// Properties 是通用的键值映射，用于配置、权限标记和原始负载数据。
type Properties map[string]any

// Sender 描述触发事件的用户。
type Sender struct {
	// ID 是源平台上的唯一用户 ID。
	ID string `json:"id"`
	// Name 是显示名或昵称。
	Name string `json:"name"`
	// Type 是发送者类别。
	Type SenderType `json:"type"`
	// Avatar 是头像 URL（如已知）。
	Avatar string `json:"avatar,omitempty"`
	// Role 保存角色标记及其他身份元数据。
	Role Properties `json:"role,omitempty"`
}

// FileInfo 携带图片、视频、音频和文件的规范化媒体元数据。
type FileInfo struct {
	// ID 是源平台上的文件 ID（如可用）。
	ID string `json:"id,omitempty"`
	// URL 是下载或访问 URL。
	URL string `json:"url,omitempty"`
	// Name 是原始文件名。
	Name string `json:"name,omitempty"`
	// MimeType 是 MIME 类型，如 image/jpeg。
	MimeType string `json:"mime,omitempty"`
	// Size 是文件大小（字节）。
	Size int64 `json:"size,omitempty"`
	// Duration 是音频或视频时长（秒）。
	Duration int `json:"duration,omitempty"`
	// Width 是媒体宽度（像素）。
	Width int `json:"width,omitempty"`
	// Height 是媒体高度（像素）。
	Height int `json:"height,omitempty"`
}

// Segment 是一段消息内容；Type 决定 ID 和 Text 的含义。
type Segment struct {
	// Type 是分段类型。
	Type SegmentType `json:"type"`
	// ID 是通用标识符，其含义取决于 Type。
	ID string `json:"id,omitempty"`
	// Text 是通用内容字段，其含义取决于 Type。
	Text string `json:"text,omitempty"`
	// File 保存媒体分段的媒体元数据。
	File *FileInfo `json:"file,omitempty"`
	// Extra 存储平台标记及辅助数据，如表情回应移除标记。
	Extra Properties `json:"extra,omitempty"`
}

// Event 是在驱动与路由器之间流转的规范化事件。
type Event struct {
	// ID 是源平台上的事件 ID。
	ID string `json:"id"`
	// Type 是事件类别。
	Type EventType `json:"type"`
	// Time 是事件发生时间。
	Time time.Time `json:"time"`
	// Platform 是源平台名称。
	Platform string `json:"platform"`
	// RoomID 是事件发生的房间或群组。
	RoomID string `json:"room_id"`
	// Sender 描述触发用户。
	Sender *Sender `json:"sender,omitempty"`
	// Segments 保存内容负载。
	Segments []Segment `json:"segments,omitempty"`
	// RefID 指向撤回、编辑、回应和回复事件的目标对象。
	RefID string `json:"ref_id,omitempty"`
	// Extra 存储平台特定的原始数据。
	Extra Properties `json:"extra,omitempty"`
}

// Reset 清空所有字段，以便事件可通过 sync.Pool 复用。
func (e *Event) Reset() {
	e.ID = ""
	e.Type = ""
	e.Time = time.Time{}
	e.Platform = ""
	e.RoomID = ""
	e.Sender = nil
	e.Segments = e.Segments[:0]
	e.RefID = ""
	e.Extra = nil
}

// BridgeNode 是桥接组中的一个端点。
type BridgeNode struct {
	// Platform 是平台名称。
	Platform string `json:"platform"`
	// RoomID 是该平台上的房间 ID。
	RoomID string `json:"room_id"`
	// Config 保存随桥接持久化的可选节点级设置。
	Config Properties `json:"config,omitempty"`
}

// BridgeGroup 是一组互相同步镜像的互联房间。
type BridgeGroup struct {
	// ID 是桥接组 ID。
	ID int64
	// Nodes 列出属于该组的端点。
	Nodes []BridgeNode
}

// RoomInfo 保存驱动返回的房间元数据。
type RoomInfo struct {
	// ID 是房间 ID。
	ID string `json:"id"`
	// Name 是房间显示名。
	Name string `json:"name"`
	// Avatar 是房间头像 URL。
	Avatar string `json:"avatar,omitempty"`
	// Topic 是房间话题或描述。
	Topic string `json:"topic,omitempty"`
}

// RoutePolicy 声明驱动如何路由桥接消息。
type RoutePolicy string

const (
	// PolicyMirror 为每个源房间创建镜像房间，由 matrix 使用。
	PolicyMirror RoutePolicy = "mirror"
	// PolicyMix 将消息聚合到配置的 hub 房间，由聊天平台使用。
	PolicyMix RoutePolicy = "mix"
)

// SendResult 报告事件单个部分在目标平台的发送结果。
type SendResult struct {
	// MsgID 是目标平台生成的消息 ID。
	MsgID string `json:"msg_id"`
	// MappingID 覆盖用于持久化映射的源对象 ID，用于表情回应。
	MappingID string `json:"mapping_id,omitempty"`
	// Error 携带该部分发送失败时的错误。
	Error error `json:"error,omitempty"`
}

// API 是驱动与核心通信所用的接口。
type API interface {
	// FindMapping 查找由源消息 ID 映射得到的目标平台消息 ID。
	FindMapping(srcPlatform, srcMsgID, dstPlatform string) (string, bool)
	// Receive 将驱动提交的规范化事件送入路由器。
	Receive(ctx context.Context, event *Event)
}

// Driver 是每个平台适配器必须实现的接口。
type Driver interface {
	// Init 启动驱动并返回其名称和路由策略。
	Init(ctx context.Context, api API) (string, RoutePolicy, error)
	// Stop 停止驱动并释放其资源。
	Stop(ctx context.Context) error
	// Send 将规范化事件投递到本平台的一个桥接节点。
	Send(ctx context.Context, node *BridgeNode, event *Event) ([]SendResult, error)
	// GetUserInfo 查询本平台上某用户的资料。
	GetUserInfo(ctx context.Context, userID string) (*Sender, error)
	// GetRoomInfo 查询本平台上某房间的元数据。
	GetRoomInfo(ctx context.Context, roomID string) (*RoomInfo, error)
	// CreateRoom 在 mix 模式下返回 hub 房间，否则创建镜像房间。
	CreateRoom(ctx context.Context, info *RoomInfo) (string, error)
}

// Config 是从 data/config.yaml 加载的根配置。
type Config struct {
	// LogLevel 选择 slog 日志级别：debug、info、warn 或 error。
	LogLevel string `yaml:"log_level"`
	// Mode 选择路由拓扑：hub 或 mesh。
	Mode string `yaml:"mode"`
	// Hub 指定 hub 模式使用的中心平台。
	Hub string `yaml:"hub"`
	// RetentDay 是消息映射的保留天数。
	RetentDay int `yaml:"retent_day"`
	// Platforms 将平台 ID 映射到其驱动配置。
	Platforms map[string]PlatformConfig `yaml:"platforms"`
}

// PlatformConfig 是单个平台的配置。
type PlatformConfig struct {
	// Driver 是要实例化的已注册驱动名称。
	Driver string `yaml:"driver"`
	// Enabled 控制是否启动该平台。
	Enabled bool `yaml:"enabled"`
	// Config 保存驱动特定的属性。
	Config Properties `yaml:"config"`
}
