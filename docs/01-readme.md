# Goto Bangumi

本项目是一个解析 RSS、获取种子并自动推送下载、重命名、通知的追番工具。

项目并发量不高，设计原则是**简单、清晰、易维护、易扩展**，不做过度抽象。

## 错误处理与重试约定

- **只重试网络类错误，不做解析重试**：`apperrors.NetworkError`（连接失败、超时、gRPC `Unavailable`/`DeadlineExceeded` 等）允许有限次重试；标题/集数解析失败、鉴权失败、配置/路径非法等确定性错误重试没有意义，直接返回错误终止并暴露问题。
- **不做未经实测确认的延迟保护**：下载器或文件查询不到目标条目时直接返回错误，不静默返回空列表当成功跳过，避免掩盖真实问题（待后续实测确有延迟再针对性处理）。
- **状态落库严格依赖成功**：例如 `Rename` 阶段必须等重命名调用返回 `nil` 后才将数据库标记为已重命名，失败时绝不写成功状态。

## 模块说明

- **RSS 解析 `internal/rss`**：解析 RSS XML，将条目转换为种子列表。
- **标题与元数据解析 `internal/parser`**：
  - 标题基础解析复用上游 `github.com/shinonomeow/AniTitleParser`（固定补丁目录 `./config/patches`）。
  - 提供零正则 Mikan 解析、TMDB 查询与本地路径解析。
- **刷新分析 `internal/refresh`**：对比新种子、识别新番剧（Mikan / TMDB / 标题解析）、按过滤规则筛选并提交任务。
- **任务流转 `internal/taskrunner`**：管理种子的生命周期（添加、批量检查与下载监控、重命名），支持单任务并发与批量轮询阶段，以种子 URL 去重，同一时间一个种子只进入一次。
- **定时调度 `internal/scheduler` / `internal/task`**：按配置周期定时触发 RSS 刷新任务。
- **种子下载 `internal/download`**：抽象下载器接口（支持 qBittorrent / CloudDrive / Alist），提供添加下载、批量状态列表、文件查询、移动与重命名。
- **重命名 `internal/rename`**：根据番剧信息与解析出的集数生成标准文件名，跳过 `0.5` 特别篇并触发通知。
- **网络请求 `internal/network`**：基于标准库 `net/http` 与 `RoundTripper` 链，提供代理、按站点限速、429/5xx 指数退避重试、GET 内存缓存与 `singleflight` 去重。
- **海报缓存 `internal/poster`**：负责海报下载（绕过 HTTP 内存缓存、图片魔数校验）与本地磁盘缓存（`./data/posters`，SHA-256 命名、原子落盘）。
- **通知 `internal/notification`**：将下载/重命名结果推送到通知渠道（Telegram）。
- **数据库 `internal/database`**：基于 SQLite + GORM 管理 RSS、番剧与种子记录。
- **Web 服务 `internal/api`**：基于标准库 `net/http` 提供后端 API 与内嵌前端（`webui/dist`）静态资源托管，支持按配置端口监听与优雅关闭。
- **配置 `internal/conf`**：读取与持久化 TOML 配置（`./config/config.toml`）。
- **日志 `internal/logger`**：基于 `slog` 与 `lumberjack` 记录日志，支持等级调整与文件轮转。

## 参考文档

- [CloudDrive2 (115open) API 实测记录与选型结论](./02-clouddrive2-api.md)
