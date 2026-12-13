# Goto Bangumi

本项目是一个解析 RSS、获取种子并自动推送下载、重命名、通知的追番工具。

项目并发量不高，设计原则是**简单、清晰、易维护、易扩展**，不做过度抽象。

## 错误处理与重试约定

- **错误语义类别（Kind）统一定义在 `internal/apperrors`**，只为"上层要据此走不同分支"的情况定义，其余仅用于日志展示的错误直接用 `fmt.Errorf`：
  - `ErrTransient`：暂时性故障（连接失败、超时、HTTP 429/5xx、gRPC `Unavailable`/`DeadlineExceeded` 等），允许有限次重试，用 `apperrors.IsRetryable(err)` 判断。
  - `ErrNotFound`：目标不存在（主要用于数据库查询给 API / 刷新判断记录是否存在）。
  - `ErrConfig`：配置/鉴权有误（主要用于 TMDB API key 401/403 时阻止静默降级）。
- **只在边界层打标签**：用 `apperrors.Mark(err, kind)` / `apperrors.New(kind, msg)`，打标签不改变错误信息、不丢失原因链。边界层包括：
  - `network`：按 HTTP 通用语义分类（传输失败/429/5xx → `ErrTransient`，401/403 → `ErrConfig`，404 → `ErrNotFound`，其他非 2xx 不打标签）。
  - `download`：只区分是否可重试——HTTP 下载器透传 `network` 错误，CloudDrive2 用 `classifyGRPC` 将暂时性 gRPC 错误标为 `ErrTransient`，其余确定性错误直接 `fmt.Errorf`。
  - `parser`：Mikan/TMDB 未找到为 `ErrNotFound`。
  - `database`：gorm 查询回调统一把 `gorm.ErrRecordNotFound` 标记为 `ErrNotFound`。
- **中间层只包装不改标签**：用 `fmt.Errorf("动作: %w", err)` 补充上下文，禁止用 `%v` 或重新 `errors.New` 截断原因链；消费层只用 `errors.Is` 判断。
- **ctx 取消不是错误类别**：调用方 ctx 取消/超时原样返回 `ctx.Err()`，不打任何标签，`IsRetryable` 对其返回 false。
- **只重试暂时性错误，不做解析重试**：标题/集数解析失败、鉴权失败、配置/路径非法等确定性错误重试没有意义，直接终止并落库暴露问题。种子流水线（`internal/pipeline`）单步操作统一用 `retryDo` 做有次数上限的重试（add 5 次×10s、rename 3 次×15s）；`DownloadWatcher` 批量拉取列表遇到暂时性错误按 15s → 60s 指数退避持续重试（不误杀在途下载，单任务由持久化 `PushedAt` 4h 超时兜底）。
- **元数据解析的降级规则**：Mikan/TMDB 返回暂时性错误或配置错误时中止本次番剧创建（下轮重试 / 暴露给用户），返回未找到或解析失败时降级到下一级解析。
- **不做未经实测确认的延迟保护**：下载器或文件查询不到目标条目时直接返回错误，不静默返回空列表当成功跳过，避免掩盖真实问题（待后续实测确有延迟再针对性处理）。
- **状态落库严格依赖成功**：例如 `Rename` 阶段必须等重命名调用返回 `nil` 后才将数据库标记为已重命名，失败时绝不写成功状态。

## 模块说明

- **RSS 解析 `internal/rss`**：纯标准库叶子包，通过显式注入的 `Getter` 拉取并解析 RSS 2.0 XML
  - 通过解析 RSS 的数据, 判断是哪个网站(主要是 Mikan 和 AniBT, 这两个网站有额外信息), 其余的网站做正常解析
  - RSS 分为:
    - 只有一个字幕组和动漫的动画, 为非聚合类, 用户想要订阅指定的动画
    - 有多个字幕组但只有一个动漫, 为聚合类, 通常这种不是用户的常见情况
    - 有一个字幕组但有多个动漫, 为聚合类, 用户想要订阅一个字幕组的所有动漫
    - 有多个字幕组和多个动漫, 为聚合类, 这是用户自己的订阅
- **标题与元数据解析 `internal/parser`**：
  - 标题基础解析复用上游 `github.com/shinonomeow/AniTitleParser`（固定补丁目录 `./config/patches`），产出纯内存 `TitleMeta`（不耦合数据库标签）。
  - 提供零正则 Mikan 解析、TMDB 查询、AniBT `BgmID` 接入、本地路径解析，以及种子到客观番剧档案与多外部源快照的聚合解析（`Analyse`）与正则过滤（`FilterTitle` / `FilterTorrent`）。
- **刷新编排 `internal/refresh`**：单遍拉取 RSS 并记录抓取状态、批量排除已知种子、优先通过外部强 ID 或 `title_mappings` 唯一索引 O(1) 路由番剧季（未命中时按 Mikan / BgmTV 优先策略跨源归并）、按字幕组动态匹配/派生 `Subscription`（不锁字幕组，支持多组并存与整番禁用静默跳过）、计算标准集数并提交下载任务，同时提供周期性全量刷新定时任务（`Task`）。
- **种子流水线 `internal/pipeline`**：以数据库 `Torrent.Status`（`pending` → `downloading` → `downloaded` → `completed` / `failed` / `disabled`）为单一事实来源，由 `Dispatcher`（容量背压与 10m 槽位让位）、`DownloadWatcher`（单协程防抖批量轮询）和 `RenamerWorker`（并发重命名与通知）三阶段协作推进；支持启动/热重载自动断点恢复、按 `failed_stage` 精准重试、关闭重命名时仍发送下载完成通知，以及删除/禁用时取消在途任务与 CAS 乐观更新。
- **定时调度 `internal/scheduler`**：纯标准库定时调度器，按配置周期定时触发注册的任务（如 `refresh.Task`）。
- **种子下载 `internal/download`**：抽象下载器接口（支持 qBittorrent / CloudDrive2），提供添加下载、批量状态列表、文件查询、移动与重命名；CloudDrive2 的 gRPC 生成代码收口在 `internal/download/clouddrivepb`。
- **重命名 `internal/rename`**：根据客观番剧档案（优先用户自定义标题）与订阅规则集数偏移量（`Subscription.Offset`）生成标准文件名，跳过 `0.5` 特别篇，落盘更新 `episodes` 单集拥有进度并触发通知；关闭自动重命名时亦提供 `NotifyDownloaded` 登记单集进度并发送完成通知。
- **网络请求 `internal/network`**：基于标准库 `net/http` 与 `RoundTripper` 链，提供代理、按站点限速、429/5xx 指数退避重试、GET 内存缓存与 `singleflight` 去重。
  - 提供基本的重试功能, 上游不应再实现对 500 等任务的重试
  - 对于超时不提供重试, 由上游自行处理
  - 缓存包含 RSS 等信息是刻意的设计, 短时间内上游可能更新不在考虑范围.
- **海报缓存 `internal/poster`**：负责海报下载（绕过 HTTP 内存缓存、图片魔数校验）与本地磁盘缓存（`./data/posters`，SHA-256 命名、原子落盘）。
- **通知 `internal/notification`**：将下载/重命名结果推送到通知渠道（Telegram）。
- **数据库 `internal/database`**：基于 SQLite（连接级开启 `foreign_keys` 与 `WAL`）+ GORM 管理 7 张正交业务表：`rss_feeds`（订阅源与抓取状态）、`animes`（客观番剧季档案与用户手改覆盖层）、`anime_sources`（统一多站点原始快照）、`subscriptions`（字幕组级追番规则与独立集数偏移）、`title_mappings`（标准化标题识别路由缓存）、`torrents`（种子流水线状态机）与 `episodes`（单集档案与落盘进度）。
- **Web 服务 `internal/api`**：基于标准库 `net/http` 提供后端 API 与内嵌前端（`webui/dist`）静态资源托管，支持按配置端口监听与优雅关闭。
- **配置 `internal/conf`**：读取与持久化 TOML 配置（`./config/config.toml`）。
- **日志 `internal/logger`**：基于 `slog` 与 `lumberjack` 记录日志，支持等级调整与文件轮转。

## 参考文档

- [CloudDrive2 (115open) API 实测记录与选型结论](./02-clouddrive2-api.md)
- [下载器错误分类与重试说明（qBittorrent / CloudDrive2）](./03-downloader-errors.md)
