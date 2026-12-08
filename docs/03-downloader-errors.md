# 下载器错误与重试说明

**总原则**：只重试 `ErrTransient`（且非 `ctx` 取消），其余直接失败。

- **启动检查**：5s → 30s 退避持续重试（不可重试则停止，等改配置）
- **Add / Rename**：分别最多重试 `5次×10s` / `3次×15s`，超限或不可重试直接落库 `failed`（记录 `failed_stage` 与 `error_msg`）
- **Downloading 批量列表（`DownloadWatcher`）**：暂时性错误按 `15s → 60s` 指数退避持续重试，不误杀正在下载的种子（单任务由持久化 `pushed_at` 4h 超时兜底）；鉴权/配置等不可重试错误暂停监控等待修复配置后重载恢复

---

## qBittorrent（HTTP，10s 超时）

**会重试**

- 网络故障（连不上、断连、读响应中断）、单次请求超时
- HTTP `429`、`5xx`

**不重试**

- Token 为空、HTTP `401` / `403`（Token 错或 qB < 5.2.0）
- HTTP `404`（地址/路径错、种子不存在）
- 其他非 2xx（如 `409` 文件已存在）、响应含 `"fail"`、JSON 解析失败
- 种子状态为 `error` / `missingFiles`
- 调用方 `ctx` 取消

---

## CloudDrive2（gRPC，30s 超时）

**会重试**

- `Unavailable`（服务不可达/网络抖动）
- `DeadlineExceeded`（单次 RPC 超时）
- `ResourceExhausted`（限流/配额受限）
- `Aborted`（并发冲突）

**不重试**

- `Unauthenticated` / `PermissionDenied`（Token 无效或无权限）
- `Check` 路径校验失败（Token/`SavePath` 为空、目录不存在、非目录、只读、不支持离线）
- 其他 `NotFound`、离线列表或目录里找不到文件
- 其余 gRPC 错误（`InvalidArgument`、`AlreadyExists`、`Internal` 等）
- RPC 返回 `Success == false`（如重复添加 `10008`、非法磁力 `10004`）
- 离线任务状态为 `OFFLINE_ERROR`
- 调用方 `ctx` 取消

**内部自处理（不报错）**

- `Add` 遇目录 `NotFound`：自动 `CreateFolder` 并重试一次
- `Check` 查限速失败：回退默认 2 QPS
- `Rename` 删空外壳目录失败：仅记 Warn
