# Relify

<div align="center">

![License](https://img.shields.io/github/license/YisRime/Relify)
![Go Version](https://img.shields.io/github/go-mod/go-version/YisRime/Relify)
![Build Status](https://img.shields.io/github/actions/workflow/status/YisRime/Relify/main.yml?branch=master)
![Release](https://img.shields.io/github/v/release/YisRime/Relify)

轻量级**跨平台**消息中继 · 不同平台用户**无缝沟通**

如果这个项目对您有帮助，请给我一个 ⭐️ Star！

**QQ 群**: [855571375](https://qm.qq.com/q/PdLMx9Jowq) - 中文用户交流、问题反馈

</div>

---

## 📖 简介

Relify 是一个高性能的跨平台消息桥接服务，基于 Go 语言开发，用于实现 **Matrix**、**QQ**、**Telegram**、**Discord**、**KOOK** 等不同即时通讯平台之间的消息互通。

### 🎯 核心优势

- **极致性能** - 基于 Go 语言开发，充分利用协程并发优势，单实例轻松处理大量消息
- **零配置启动** - 首次运行自动生成默认配置，智能识别消息流向，自动建立房间映射关系
- **完整消息支持** - 不仅传递文本，还支持图片、视频、音频、文件等多媒体内容
- **高级特性同步** - 消息撤回、回复引用、@提及等高级功能跨平台同步
- **架构清晰** - 简洁的驱动接口设计，轻松扩展支持新的聊天平台
- **可靠稳定** - SQLite 持久化存储，消息映射关系不丢失，服务重启后自动恢复
- **数据安全** - 所有消息处理本地化，不依赖第三方云服务

### 💡 适用场景

- **开源社区桥接** - 连接 Matrix 开源社区与 QQ、Telegram 等国内国际主流平台
- **团队协作** - 统一不同部门使用的多种聊天工具
- **机器人集成** - 构建跨平台的智能客服或通知系统
- **多平台管理** - 在一个客户端管理多个平台的消息

## ✨ 特性

- ✅ **文本消息** - 支持 Markdown 格式、表情符号
- ✅ **多媒体消息** - 图片、视频、音频、文件跨平台传输
- ✅ **回复引用** - 保留消息上下文，支持引用链追溯
- ✅ **消息撤回** - 跨平台撤回，保持操作一致性
- ✅ **@提及** - 跨平台用户提及和通知
- ✅ **元数据同步** - 发送者昵称等信息自动同步

## 🔌 支持平台

| 平台 | 驱动 | 接入方式 | 说明 |
| --- | --- | --- | --- |
| Matrix | `matrix` | AppService | 开放的去中心化通讯协议 |
| QQ（OneBot v11） | `onebot` | 正向 / 反向 WebSocket | 需 [Lagrange](https://github.com/LagrangeDev/Lagrange.Core)、[NapCat](https://github.com/NapNeko/NapCatQQ) 等实现 |
| QQ（Milky） | `milky` | HTTP API + WebSocket 事件 | [Milky](https://milky.ntqqrev.org/) 协议实现 |
| QQ（官方 API） | `qq` | WebSocket | QQ 开放平台机器人 |
| Telegram | `telegram` | Bot API 长轮询 | 需通过 [@BotFather](https://t.me/BotFather) 创建 Bot |
| Discord | `discord` | Bot API | 需在 [Discord Developer Portal](https://discord.com/developers/applications) 创建应用 |
| KOOK | `kook` | Bot API | 需在 [KOOK 开发者平台](https://developer.kookapp.cn/) 创建应用 |

## 📦 快速开始

### 前置要求

- 一个您希望桥接的平台的账号 / 机器人凭据（例如 Matrix 服务器、OneBot 实现、Telegram Bot Token 等）

### 安装

#### 一键脚本（Linux / macOS）

```bash
curl -fsSL https://raw.githubusercontent.com/YisRime/Relify/master/install.sh | bash
```

#### 手动下载

从 [Releases](https://github.com/YisRime/Relify/releases) 下载适合您系统的版本。

#### 源码编译

```bash
git clone https://github.com/YisRime/Relify.git
cd Relify
go build -o relify ./cmd/relify
```

### 首次运行

在目标目录下首次运行时，会自动生成默认配置文件 `data/config.yaml`，随后退出：

```bash
./relify
# Config Generated, path: data/config.yaml
```

编辑 `data/config.yaml` 启用您需要的平台后，再次运行即可开始桥接。

### 配置

```yaml
# 基础配置
log_level: "info"       # 日志级别: debug | info | warn | error
mode: "hub"             # 运行模式: hub（星型拓扑）| mesh（网状拓扑）
hub: "matrix"           # 中心平台 ID（hub 模式必填，需为 platforms 中的键名）
retent_day: 7           # 消息映射关系保留天数

platforms:
  # Matrix（默认中心平台）
  matrix:
    driver: "matrix"
    enabled: true
    config:
      api_url: "http://localhost:8448"   # Homeserver 地址
      domain: "your.domain"              # 您的 Matrix 域名
      appservice:
        id: "relify"
        token: "relify"                  # 建议修改为随机长字符串
        namespace: "relify_"
        listen: "http://localhost:6168"  # AppService 回调监听地址

  # QQ - OneBot v11 实现（Lagrange / NapCat 等）
  onebot:
    driver: "onebot"
    enabled: true
    config:
      address: "ws://localhost:3001"     # OneBot 正向 WebSocket 地址
      access_token: ""                   # 与 OneBot 端 access_token 一致
      listen: ""                         # 留空则不启用反向 WebSocket 服务
      hub_chat: ""                       # hub 模式下该平台的默认桥接群号

  # QQ - Milky 协议
  milky:
    driver: "milky"
    enabled: false
    config:
      api_url: "http://localhost:3000"
      access_token: ""
      event_transport: "websocket"       # 事件获取方式: websocket | webhook
      listen: ""                         # webhook 模式下的监听地址
      hub_chat: ""

  # QQ - 官方开放平台机器人
  qq:
    driver: "qq"
    enabled: false
    config:
      app_id: ""
      app_secret: ""
      api_url: "https://api.sgroup.qq.com"
      hub_chat: ""
      hub_chat_type: "group"             # group | guild

  # Telegram Bot
  telegram:
    driver: "telegram"
    enabled: false
    config:
      token: ""                          # BotFather 下发的 Token
      api_url: "https://api.telegram.org"  # 可替换为反代地址
      poll_timeout: 30
      hub_chat: ""

  # Discord Bot
  discord:
    driver: "discord"
    enabled: false
    config:
      token: ""
      api_url: "https://discord.com/api"
      hub_chat: ""
      ignore_bots: true                  # 是否忽略其他 Bot 的消息

  # KOOK Bot
  kook:
    driver: "kook"
    enabled: false
    config:
      token: ""
      api_url: "https://www.kookapp.cn/api/v3"
      hub_chat: ""
      ignore_bots: true
```

#### 桥接模式

- **hub（星型拓扑）**：所有消息经由中心平台（`hub` 指定的平台）转发，中心平台上的会话是桥接的枢纽。`hub_chat` 用于指定各平台上参与桥接的默认会话（群组 / 频道）。
- **mesh（网状拓扑）**：平台之间直接互相同步，无需中心平台。

#### 注册 AppService（仅 Matrix）

创建 `registration.yaml` 文件：

```yaml
id: relify
url: http://localhost:6168
as_token: relify                        # 与 config.yaml 中的 token 保持一致
hs_token: relify                        # 与 config.yaml 中的 token 保持一致
sender_localpart: relify                # 此项为固定要求
namespaces:
  users:
    - exclusive: true
      regex: "@relify_.*:your.domain"   # 与 config.yaml 中的 namespace 保持一致
  aliases:
    - exclusive: true
      regex: "#relify_.*:your.domain"   # 与 config.yaml 中的 namespace 保持一致
  rooms: []
```

然后在 Synapse 中进行注册，修改 `homeserver.yaml`：

```yaml
app_service_config_files:
  - /path/to/registration.yaml
```

或是使用 Conduit，使用管理员命令进行注册。

### 启动

```bash
# 前台运行（测试）
./relify

# 使用 systemd（推荐，一键脚本会自动注册服务）
sudo systemctl enable --now relify
```

服务日志以 JSON 格式同时输出到控制台与 `data/logs/` 目录。

## 🏗️ 架构

```
Matrix ──────┐                     ┌────── Telegram
QQ (OneBot) ─┤   Driver 统一接口    ├────── Discord
QQ (Milky)  ─┤   →  Core 路由  →   ├────── KOOK
QQ (官方)  ──┘                     └────── 更多平台
```

- **Driver**：每个平台一个独立驱动，负责协议接入与消息格式转换，实现统一的内部消息模型
- **Router**：根据 hub / mesh 模式维护房间映射关系，决定消息的转发目标
- **Store**：SQLite 持久化消息映射，服务重启后自动恢复

## 🙏 致谢

Relify 的诞生离不开以下优秀的开源项目：

- [Matrix](https://matrix.org/) - 开放的去中心化通讯协议标准
- [mautrix-go](https://github.com/mautrix/go) - 强大的 Matrix Go SDK
- [Lagrange](https://github.com/LagrangeDev/Lagrange.Core) - 优秀的 NTQQ 协议实现
- [NapCat](https://github.com/NapNeko/NapCatQQ) - 现代化的 OneBot 实现

## 📄 开源协议

本项目采用 [License](./LICENSE) 开源协议。

[![Star History Chart](https://api.star-history.com/svg?repos=YisRime/Relify&type=Date)](https://star-history.com/#YisRime/Relify&Date)
