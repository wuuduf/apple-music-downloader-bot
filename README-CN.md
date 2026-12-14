# Apple Music Telegram Bot (Go)

[English](README.md) · 简体中文

面向 Telegram 场景的 Apple Music 下载机器人，支持歌曲、专辑、播放列表、电台、MV、艺人和策展人页面，并提供任务队列、缓存复用、运行时恢复、用户权限与订阅监控。

示例 Bot：[@jellyamdl_bot](https://t.me/jellyamdl_bot)

## Telegram Mini App「声屿」

在私聊发送 `/start` 或 `/help`，点击「打开声屿」，即可搜索歌曲、专辑和艺人，收藏专辑，按曲目创建任务并查看发送结果。已有链接也可以直接发给 Bot。

[启用与回滚](docs/MINIAPP-DEPLOY.zh-CN.md) · [页面与接口](docs/MINIAPP-DESIGN.zh-CN.md) · [项目审查](docs/PROJECT-REVIEW.zh-CN.md) · [桌面截图](docs/miniapp-previews/desktop.png) · [手机截图](docs/miniapp-previews/mobile.png) · [离线原型](docs/miniapp-prototype/index.html)

Mini App 默认关闭，启用需要 SQLite 和独立 HTTPS 域名。获准用户可浏览目录、收藏专辑、订阅艺人新发行，在[任务页](docs/miniapp-previews/history.png)按来源查看 Mini App 任务和本人 Bot 私聊记录。新发行提醒仅发送 Apple Music 链接。管理员可在「我的」查看[近七天看板](docs/miniapp-previews/dashboard.png)，并通过 `telegram-miniapp-allowed-albums` 指定 Mini App 允许在私聊发送的专辑。

**升级前请先停机，备份整个运行目录和配置。** 即使未启用 Mini App，启动新版 Bot 也会把 SQLite 升至版本 3。回滚旧程序需要恢复升级前的数据库。Compose 用户还需将 Telegram API 凭据迁移到环境变量。

## 项目关系

当前仓库：[`wuuduf/applemusic-telegram-bot`](https://github.com/wuuduf/applemusic-telegram-bot)

继承链：

1. `alacleaker/apple-music-alac-downloader`
2. `zhaarey/apple-music-downloader`
3. `moeleak/apple-music-downloader-bot`
4. `wuuduf/applemusic-telegram-bot`（本仓库）

本仓库在上游基础上继续演进，重点是 Telegram 运行时稳定性、队列恢复、管理能力，以及 Mini App 私聊体验。仓库自带的 Compose 使用单账号 `wrapper`，多账号组件需独立部署。

## 核心能力

- 下载类型：`song` / `album` / `playlist` / `station` / `music-video`
- 艺人处理：全部专辑、全部歌曲、MV、主页图、专辑封面和动态封面
- 策展人处理：展开策展页面中的专辑列表
- 音频格式：ALAC、Atmos、AAC 及可选的 FFmpeg 后处理
- 扩展输出：静态封面、动态封面、LRC/TTML 歌词、歌曲赏析
- Telegram 发送：逐个发送或 ZIP，文件超限时自动回退
- Telegram `file_id` 缓存：音频、视频和 ZIP 可直接复用
- 任务系统：1～4 Worker、队列查询、单任务取消、状态快照恢复
- 稳定性：`retry_after` 全局背压、资源守卫、目录配额清理、错误日志轮转、每日自动重启
- 权限系统：chat 白名单、管理员、用户白名单模式和黑名单
- 归档系统：歌曲实时归档、缓存音频批量转存
- 艺人订阅：检测新专辑、临时发行记录及正式刷新下载
- Wrapper 后端：支持旧单账号 `wrapper`，也支持多账号 `wrapper-manager + wrapper-shim`

## 运行依赖

### 源码运行

- Go `1.26.0`，推荐使用 `go.mod` 指定的 toolchain `1.26.12`（本地 Go 版本较低时，`go` 命令会自动下载该版本）
- [wrapper](https://github.com/WorldObservationLog/wrapper)，或 [wrapper-manager](https://github.com/WorldObservationLog/wrapper-manager) + 本仓库的 `wrapper-shim`
- [MP4Box / GPAC](https://gpac.io/downloads/gpac-nightly-builds/)
- [mp4decrypt / Bento4](https://www.bento4.com/downloads/)（MV）；非 amd64 Docker 镜像会使用仓库内置 Go fallback
- `ffmpeg`（FLAC、动态封面及可选转码）

### Docker Compose

Docker 镜像已经安装 Bot 所需的 GPAC、FFmpeg 和解密工具；宿主机主要需要：

- Docker Engine / Docker Desktop
- Docker Compose v2（`docker compose`）
- `make`（仅 `wrapper-manager` 账号管理快捷命令需要）

## 快速开始（源码运行）

### 1. 准备配置

```bash
test -e config.yaml || cp config.example.yaml config.yaml
```

至少设置：

- `telegram-bot-token`，或环境变量 `TELEGRAM_BOT_TOKEN`
- `media-user-token`（歌词、AAC-LC、Station、MV 等功能需要）
- 可访问的 `decrypt-m3u8-port` 与 `get-m3u8-port`

`authorization-token` 通常无需填写，程序会自动从 Apple Music Web 获取并缓存临时 Token。

常用可选配置：

- `storefront`：默认搜索区，例如 `us` / `jp`
- `telegram-allowed-chat-ids`：允许使用 Bot 的 chat
- `telegram-admin-user-ids`：管理员 user ID
- `telegram-forward-chat-id`：归档群 chat ID
- `telegram-proxy-url` / `telegram-no-proxy`：Telegram API 网络策略

完整字段见 [`config.example.yaml`](./config.example.yaml)。

#### 独立获取中文元数据和歌词（可选）

```yaml
storefront: "tr"           # 音频下载/搜索所用区保持不变
metadata-storefront: "cn"  # 优先尝试中文标签和歌词；留空默认关闭
```

启用后依次尝试配置区、`cn`、`tw`、`hk`、`us`（去重），歌词最终回退到原下载区。相同歌曲 ID 的 ISRC 不得冲突；跨区 ID 不同时要求精确 ISRC、有效时长且相差不超过 2 秒，匹配不唯一或搜索结果仍有分页时不采用。只使用目录实际提供的中文字段；原字段已含汉字时保留原值（包括实际写入的流派和专辑歌手），不翻译或猜测。找不到匹配时保留原标签和可用歌词。

元数据不会修改音频下载区、原始曲目或文件命名；每首歌的辅助查询共享最多 8 秒预算，并为原区歌词回退预留时间。已有本地文件和 Telegram `file_id` 缓存不会自动重写标签，需要强制重新下载才能应用新设置。该选项仅影响歌曲下载时写入的标签及关联歌词，不改变独立 `/ly` 歌词导出和搜索结果。

### 2. 启动 Telegram Bot

先单独启动并登录 `wrapper` 或 `wrapper-manager`，然后运行：

```bash
go run . --bot
```

### 3. CLI 模式

```bash
# 下载专辑
go run . 'https://music.apple.com/us/album/.../1234567890'

# 下载单曲
go run . --song 'https://music.apple.com/us/song/.../1234567890'

# 搜索
go run . --search song 'Taylor Swift'
```

可用 CLI 参数以源码注册为准：

```bash
go run . --help
```

## Telegram 命令

### 常用命令

- `/start`、`/help`、`/h`：帮助，启用 Mini App 后在获准的私聊显示入口
- `/i`：查看当前 `chat_id`；也可按资源 ID 下载
- `/sg <关键词>`：搜索歌曲
- `/dg <歌名或 歌手 - 歌名>`：点歌，直接下载第一个匹配歌曲（无需选择面板）
- `/sa <关键词>`：搜索专辑
- `/sr <关键词>`：搜索艺人
- `/s <song|album|artist> <关键词>`：统一搜索
- `/u <Apple Music 链接...>`：解析并下载一个或多个链接
- `/rf <Apple Music 链接>`：清除缓存并强制重新下载、上传
- `/ap <artist-url|artist-id>`：导出艺人主页图、专辑封面和动态封面
- `/cv <url|type id>`：仅下载静态封面
- `/ac <url|type id>`：仅下载动态封面
- `/ly <song|album target>`：导出歌词文件
- `/status`：查看全局队列、Worker 和运行指标
- `/queue`：查看当前 chat 的排队与运行任务
- `/history [n]`（别名 `/hist`）在私聊中合并本人已结束的 Bot 和 Mini App 任务，在群内仅列出本群记录。
- `/quota`：查看自己的下载额度（可连续发起的次数、最近 24 小时已用/上限、恢复时间）
- `/cancel <request_id>`：取消当前 chat 的指定任务
- `/st [value]`：查看或修改格式、歌词、语言、ZIP、Worker、自动附件和歌曲赏析设置
- `/amwhoami`：查看当前 `user_id / chat_id`

### ID 与批量下载

- `/songid`
- `/albumid`
- `/playlistid`
- `/stationid`
- `/mvid`
- `/artistid`
- `/id <song|album|playlist|station|mv|artist|curator> <id...>`

支持在一条消息中发送多个 Apple Music 链接；多个 ID 可使用空格、英文/中文逗号或英文/中文分号分隔。

```text
/songid 123 456 789
/albumid 111,222,333
/id curator 1702073195

https://music.apple.com/us/album/.../123
https://music.apple.com/us/playlist/.../pl.xxxxx
https://music.apple.com/us/curator/100-best-albums/1702073195
```

### 管理员与订阅命令

- `/amadmin`：管理员面板
- `/amwlon` / `/amwloff`：开启/关闭用户白名单模式
- `/amwladd <user_id>` / `/amwldel <user_id>`：添加/移除白名单用户
- `/amban <user_id>` / `/amunban <user_id>`：封禁/解封用户
- `/amcachepush`：将音频缓存按顺序转存到归档群
- `/sub artist <artist-url|artist-id>`：订阅艺人新专辑
- `/sub list [enabled|paused]`：查看订阅
- `/sub pause|resume|del <subscription_id>`：暂停、恢复或删除订阅
- `/subtemp [list|pending|ready|refreshed|artist <关键词>|album <关键词>]`：查看临时发行记录
- `/subrefresh <temporary_release_id>`：正式刷新单个临时发行
- `/subrefreshall`：刷新所有已到期临时发行

`/amwladd`、`/amwldel`、`/amban`、`/amunban` 也支持回复目标用户消息后不带 `user_id` 执行。

权限顺序：

1. `telegram-allowed-chat-ids` 进行 chat 级准入
2. 管理员始终通过用户级校验
3. 黑名单优先于普通白名单
4. 白名单模式开启时，仅管理员和白名单用户可用
5. Inline Query 没有 chat 上下文，只执行用户级权限校验

## 关键运行配置

### Telegram 与权限

- `telegram-bot-token`
- `telegram-api-url`
- `telegram-proxy-url` / `telegram-no-proxy`
- `telegram-allowed-chat-ids`
- `telegram-admin-user-ids`
- `telegram-user-whitelist-enabled`
- `telegram-forward-chat-id` / `telegram-forward-enabled`
- `lastfm-api-key`：启用歌曲赏析来源

### 缓存、恢复和监控

- `telegram-drop-pending-updates-on-start: false` 补收 Telegram 在停机期间保留的消息，旧命令也可能执行。示例配置选择补收；设为 `true` 或不配置时沿用旧行为，每次启动清空积压。这不影响已保存的下载任务。
- 消息分发队列满时等待，不再因单个聊天拥堵而丢弃消息。同一聊天按接收顺序处理，同批其他聊天可先处理；整批进入内存后才推进轮询偏移量。去重只在本轮运行内有效，进程中断仍可能丢失或重复处理消息。下载队列满时仍会拒绝新任务。
- Bot 重启时优先恢复运行中被打断的任务，再按入队时间恢复等待中的任务。Bot 和 Mini App 等待下载槽位或相同资源时均可取消。已取消的 Bot 任务不会随正常关停快照重新排队。
- `/metrics` 的 `amdl_telegram_updates_{received,duplicate,completed,skipped}_total` 分别统计收到、重复、处理结束和关停时跳过的更新，不含启动时在 Telegram 端清空的消息。`amdl_telegram_update_batches_blocked_total` 统计因队列满而等待的批次数。
- `telegram-storage-backend` 默认为 `sqlite`。`telegram-db-file` 留空时，在 `telegram-cache-file` 同目录创建 `telegram.db`，持久化权限状态、任务、缓存与历史。
- `telegram-cache-file` 和 `telegram-state-file` 指向首次迁移的旧缓存与状态文件。显式使用 `json` 时仍读写这些文件，无法启用 Mini App。
- 首次导入旧数据后，程序会尝试将源文件改名为 `*.migrated`。SQLite 打不开、权限状态导入失败或已有权限状态无法读取时，Bot 停止初始化。请先排查路径、权限和磁盘，避免用空目录或过期 JSON 覆盖当前状态。
- 使用本地磁盘并挂载整个运行目录。旧 JSON 模式也要挂载目录，以便原子替换文件。备份、迁移与回滚见[操作说明](docs/MINIAPP-DEPLOY.zh-CN.md)。
- `telegram-metrics-interval-sec` 和 `telegram-metrics-listen-addr` 控制监控，`telegram-subscription-check-interval-sec` 控制订阅检查频率。
- Bot 与 Mini App 共用每人短时限流和滚动 24 小时额度。SQLite 或旧版 JSON 存储会保存用量，手动和定时重启后继续计数。可通过 `/quota` 或「我的」查看。

### 资源与清理

- `telegram-download-max-gb`
- `telegram-cleanup-interval-sec`
- `telegram-cleanup-scan-interval-sec`
- `telegram-cleanup-protect-sec`
- `telegram-resource-check-interval-sec`
- `telegram-min-free-disk-mb`
- `telegram-min-free-tmp-mb`
- `telegram-max-memory-mb`

## Docker Compose 部署

默认启动 `wrapper-2`、`telegram-bot-api-2`、`bot-2`。仅首次登录用的 `wrapper-init-2` 属于 `init` profile。已有实例先按[升级与备份步骤](docs/MINIAPP-DEPLOY.zh-CN.md)核对数据路径。

### 1. 准备配置和凭据

```sh
git clone https://github.com/wuuduf/applemusic-telegram-bot.git
cd applemusic-telegram-bot
umask 077
test -e config.yaml || cp config.example.yaml config.yaml
test -e .env || cp .env.example .env
mkdir -p rootfs/data data/telegram-bot-api downloads bot-runtime
```

Bot 容器以普通用户运行（默认 UID/GID 1000），不再使用 root。如果宿主机当前用户不是 1000，在 `.env` 里把 `APP_UID`、`APP_GID` 改成 `id -u`、`id -g` 的输出，让容器能读 `config.yaml`、写 `downloads` 和 `bot-runtime`。

**从旧版（root 运行）升级时**，旧容器写入的文件属于 root，需要执行一次：

```sh
docker compose stop bot-2
sudo chown -R "$(id -u):$(id -g)" downloads bot-runtime
docker compose up -d --build bot-2
```

自定义了下载或运行目录的实例，对实际挂载的目录执行同样的 `chown`。

在 `.env` 填写 `TELEGRAM_API_ID`、`TELEGRAM_API_HASH` 和 `TELEGRAM_BOT_TOKEN`。已有 `config.yaml` 中的非空 `telegram-bot-token` 优先。首次登录 Wrapper 还需 `APPLE_ID` 和 `APPLE_PASSWORD`，登录成功后可从 `.env` 移除这两项。不要分享 `.env`、初始化日志或完整的 `docker compose config` 输出。

修改 `config.yaml` 中对应字段。已有实例保留原有存储位置。以下示例使用默认容器服务名和挂载路径。

```yaml
telegram-api-url: "http://telegram-bot-api-2:8081"
decrypt-m3u8-port: "wrapper-2:10020"
get-m3u8-port: "wrapper-2:20020"
alac-save-folder: "/downloads/alac"
aac-save-folder: "/downloads/aac"
atmos-save-folder: "/downloads/atmos"
telegram-storage-backend: "sqlite"
telegram-cache-file: "/app/runtime/telegram-cache.json"
telegram-db-file: "/app/runtime/telegram.db"
```

### 2. 初始化并启动

Wrapper 默认使用 AMD64。ARM64 主机请先按[部署指南](docs/MINIAPP-DEPLOY.zh-CN.md)调整两个 Wrapper 服务的镜像与平台。已有可用登录状态时跳过 `wrapper-init-2`。

```sh
docker compose config --quiet
docker compose --profile init run --rm wrapper-init-2
```

完成登录后，普通 Bot 使用以下命令启动。若同时启用 Mini App，请改用[部署指南中的双文件命令](docs/MINIAPP-DEPLOY.zh-CN.md)，通过宿主机反向代理提供 HTTPS。

```sh
docker compose up -d --build
docker compose ps
docker compose logs -f bot-2
```

仅重建普通 Bot 可执行 `docker compose up -d --build --no-deps bot-2`。单独部署多账号组件时，参见 [wrapper-shim](wrapper-shim/README.md) 和 [wrapper-manager 管理 CLI](tools/wrapper-manager-cli/README.md)。

`telegram-bot-api-2` 固定使用 `aiogram/telegram-bot-api` 的指定版本，避免上游新版本意外改变现有部署。升级时修改 `docker-compose.yml` 中的标签，再执行 `docker compose pull telegram-bot-api-2 && docker compose up -d telegram-bot-api-2`。

## Docker 单容器模式（可选）

下面只启动 Bot；Wrapper 和 Telegram API 必须已经可从容器访问：

```bash
docker build -t applemusic-telegram-bot \
  --build-arg APP_UID="$(id -u)" --build-arg APP_GID="$(id -g)" .

docker run --rm -it \
  --network host \
  -v "$PWD/config.yaml":/app/config.yaml:ro \
  -v "$PWD/downloads":/downloads \
  -v "$PWD/bot-runtime":/app/runtime \
  -e TELEGRAM_BOT_TOKEN=your_bot_token \
  applemusic-telegram-bot --bot
```

## 项目结构

```text
applemusic-telegram-bot/
├── main.go                         # 根 CLI/Bot 入口
├── cmd/
│   ├── applemusic-telegram-bot/    # 可独立构建的应用入口
│   └── mp4decrypt-fallback/        # 非 amd64 Docker 解密 fallback
├── internal/
│   ├── app/                        # Telegram、任务队列、下载流水线
│   │   └── miniapp/               # 随 Go 程序嵌入的 HTML、CSS 和 JavaScript
│   ├── catalog/                    # Apple Music Catalog/艺人/策展人访问
│   ├── cli/                        # CLI 会话与运行逻辑
│   └── storage/                    # 缓存与持久化辅助
├── utils/                          # Apple API、歌词、媒体处理等
├── wrapper-shim/                   # wrapper TCP 到 manager gRPC 的兼容层
├── tools/wrapper-manager-cli/      # manager 登录/登出/状态 CLI
├── docker-compose.yml
├── docker-compose.miniapp.yml      # 可选的本机端口映射
├── config.example.yaml
├── Makefile
└── Dockerfile
```

## 开发与验证

```bash
# Go 主项目
go test ./...
go build .

# wrapper-shim（go.sum 已提交）
cd wrapper-shim
go test ./...
go build ./cmd/wrapper-shim

# wrapper-manager 管理 CLI 状态机测试
cd ..
make wmcli-test
```

## 安全提示

- 不要提交 `.env`、`config.yaml`、`media-user-token`、Telegram Bot Token、Apple ID 密码或 `accounts.tsv`
- 独立部署 `wrapper-manager` 时，将管理端口限制在回环地址或受信网络
- `wrapper-shim` 不提供认证或 TLS，应只运行在受信任的 Docker 网络
- 本地 Telegram Bot API 使用 HTTP 时，只应通过受信任的容器网络访问

## 致谢

- [moeleak/apple-music-downloader-bot](https://github.com/moeleak/apple-music-downloader-bot)
- [zhaarey/apple-music-downloader](https://github.com/zhaarey/apple-music-downloader)
- [WorldObservationLog/wrapper](https://github.com/WorldObservationLog/wrapper)
- [WorldObservationLog/wrapper-manager](https://github.com/WorldObservationLog/wrapper-manager)
