# CloudDrive2 (115open) API 实测记录与选型结论

本文档记录对 CloudDrive2 gRPC API（基于 [proto/clouddrive.proto](../proto/clouddrive.proto) `v1.2.0`）在 `115open` 网盘下的真实行为探针结果，用于指导 [internal/download/clouddrive.go](../internal/download/clouddrive.go) 的 API 选型与实现。

探针测试源码：[internal/download/clouddrive_probe_test.go](../internal/download/clouddrive_probe_test.go)（`//go:build clouddrive_probe`）。

---

## 一、Stage 0：系统信息、权限与能力位（已实测）

| API | 实测结果 | 结论 |
|---|---|---|
| `GetSystemInfo` | 无需额外权限，正常返回 `IsLogin`、`SystemReady`、`HasError`、`SystemMessage`（普通 token 下 `FullUserName` 为空） | 可用于连通性与就绪状态检查 |
| `GetApiTokenInfo` | 尽管 proto 注释标注为 public method，但实际返回 `grpc_code=PermissionDenied ("token management permission required")` | **淘汰**：普通 API Token 不可用，不能用于启动权限自检 |
| `GetAllCloudApis` | 需要勾选 `Get Cloud APIs` 权限，否则返回 `PermissionDenied ("get cloud apis permission required")` | 非必需：可用 `FindFileByPath` 的内嵌 `CloudAPI` 替代获取云盘名与账号 ID（仅在需要调用 `GetCloudAPIConfig` 拿 QPS 时才需要此权限） |
| `FindFileByPath` | 仅需 `allow_list` 权限：<br>1. 路径匹配**不区分大小写**（传入 `/115Open/磁力处理` 返回规范路径 `fullPath="/115open/磁力处理"`）；<br>2. **自带内嵌 `CloudAPI` 字段**（含 `name="115open"`、`userName="<uid>"`、`readOnly=false`、`eventListenerRunning=false`）；<br>3. 115open 目录能力位：`canOfflineDownload=true`、`supportOfflineMgmt=true`、`canSearch=true`、`hasDetailProps=true`、`readOnly=false`、`canSyncFromCloud=false`、`dirCacheTTL=0` | **核心推荐 API**：一次 unary RPC 即可同时完成路径校验、获取规范路径、获取 `cloudName`/`userName` 与能力位检查 |
| `SyncFileChangesFromCloud` | 115open 能力位 `canSyncFromCloud=false` | **淘汰**：115open 不支持云端增量同步 |
| `GetSpaceInfo` | 正常返回 `totalSpace`、`usedSpace`、`freeSpace` | 可用（可选） |
| `GetOfflineQuotaInfo` | 用 `FindFileByPath` 拿到的 `cloudName` + `userName` 直接调用成功，正常返回 `total`、`used`、`left` | 可用；同时证实 **`CloudAPI.UserName` 就是 `cloudAccountId`**，无需 `Get Cloud APIs` 权限 |
| `GetCloudAPIConfig` / `GetCloudAPIQps` | 需 `Get Cloud APIs` 权限（当前测试 token 未开，暂未测） | 可选（用于读取动态 QPS，未开权限时用默认限速） |

> **关键发现：`dirCacheTTL=0`**
> CD2 对该目录缓存默认不过期，离线下载完成后读取新文件必须关注缓存刷新策略（见 Stage 3）。

---

## 二、Stage 1：目录确认、创建、属性与删除（已实测）

| API | 测试场景 | 实测结果 | 结论 |
|---|---|---|---|
| `FindFileByPath` | 存在目录（`parent=""`+全路径 vs `parent`+子名） | 两种传参结果完全一致，正常返回 `id`、`name`、`fullPath`、`isDir=true` | **首选判存在 API** |
| `FindFileByPath` | 不存在路径（两种传参） | 均稳定返回 **`grpc_code=NotFound`** | 可直接通过 `status.Code(err) == codes.NotFound` 准确判断不存在 |
| `CreateFolder` | 单级创建 `level1` | `success=true`，返回新建目录信息（含 `id`、`fullPath`） | **首选建目录 API** |
| `CreateFolder` | 重复创建同名目录 `level1` | **`success=true`，返回原目录相同 `id`** | **天生幂等**，无需先查再防重 |
| `CreateFolder` | `folderName` 含多级路径 `"multi/nested/dir"` | **`success=true`**，一次 RPC 自动递归建出全部 3 级目录 | **天生支持多级递归创建（`mkdir -p`）**，无需客户端逐级创建 |
| `CreateFolder` | `parentPath` 本身不存在（`.../ghost_parent` + `child`） | **`success=true`**，连不存在的父目录一起自动创建 | 进一步确认服务端内部实现为完整 `mkdir -p` |
| `GetFileDetailProperties` | 空目录 vs 非空目录 | 空目录返回 `files=0 folders=0 size=0`；非空目录递归统计子项（含嵌套子目录） | **推荐用于 O(1) 判空目录** |
| `DeleteFile` | 删除目录 | `success=true` | 正常可用 |
| `GetMetaData` | 对目录调用 | 返回 `grpc_code=Internal ("Unknown image format")` | **淘汰**：用于图片/媒体元数据，非通用文件属性 |
| `GetSearchResults` | 沙箱内按名搜索目录 | 能搜到结果，但返回的是虚拟路径 `.../[Search]level1/level1` 且 `originalPath=""` | **不推荐作首选**：需额外解析真实路径，不如 `FindFileByPath` / `GetSubFiles` 直接 |

---

## 三、Stage 2：发送种子链接离线下载（已实测）

| API | 测试场景 | 实测结果 | 结论 |
|---|---|---|---|
| `AddOfflineFiles` | `ToFolder` 不存在 | 返回 **`grpc_code=NotFound`**（`find by path: ... not found`），而非 `Success=false` | 提交前调用 `CreateFolder` 确保目录存在，或捕获 `NotFound` |
| `AddOfflineFiles` | Hybrid (V1+V2) 完整 `MagnetURI`（含 `btih`+`btmh`+tracker） | **`success=true`，`resultFilePaths=[]`**；115open 直接识别并按 V1 hash 创建任务 | 无需手工剥离 V2/tracker；同时确认 **`ResultFilePaths` 永远为空**，不可用于标识任务 |
| `AddOfflineFiles` | 纯 V1 磁力 + `CheckFolderAfterSecs=5` | `success=true`，`resultFilePaths=[]`；CD2 会在 5 秒后刷新目标目录 | 推荐设置 `CheckFolderAfterSecs` |
| `AddOfflineFiles` | 重复提交同一磁力（同目录 / 不同目录 / 精简纯 V1 换壳） | 返回 **`grpc_code=Internal`**，msg 含 `code: 10008, message: 任务已存在，请勿输入重复的链接地址` | 115open 按账号全局去重（跨目录也报 `10008`），可通过 `10008` 识别重复提交 |
| `AddOfflineFiles` | `urls` 多条换行拼接批量提交 | 即使两条均已重复，仍返回 **`success=true`**（静默吞掉单条错误） | **不推荐批量拼接提交**，应逐条提交以准确感知单条结果与 `10008`/错误码 |
| `AddOfflineFiles` | 非法磁力链接 | 返回 **`grpc_code=Internal`**，msg 含 `code: 10004, message: 错误的链接` | 明确为不可重试业务错误 |
| `RemoveOfflineFiles` | `DeleteFiles=false` + `FindFileByPath` 拿到的 `cloudName`/`userName` | `success=true`，成功清理离线任务记录且保留文件 | 正常可用，不依赖 `GetAllCloudApis` 权限 |

---

## 四、Stage 3：进度查询与落盘文件发现（已实测）

### 4.1 离线列表 API 对比：`ListOfflineFilesByPath` vs `ListAllOfflineFiles`

| API | 测试入参 | 实测结果 | 结论 |
|---|---|---|---|
| `ListOfflineFilesByPath` | `Path="/115open"` 或父目录 `<sandbox>`（`force=false/true`） | `count=0`，**查不到子目录里的任务** | **严格按精确单层 `toFolder` 过滤**！如果不同番剧下到不同子目录，用根 `SavePath` 查会全部漏掉 |
| `ListOfflineFilesByPath` | `Path="<sandbox>/dl"`（精确 `toFolder`） | `count=1`，命中目标；返回 `status(quota, total)` | 仅适合所有任务下到同一个固定目录的场景，且不提供分页元数据 |
| `ListAllOfflineFiles` | `page=0` / `page=1`，`path=nil` / `path=<dlDir>` | **忽略 `path` 参数，返回账号全量离线列表**；`page` 为 **1-based**（传 0 自动返回 `pageNo=1`），完整返回 `pageNo`、`pageRowCount`、`pageCount`、`totalCount` | **推荐作为主查询 API**：不依赖任务在哪个目录，支持翻页 `1..pageCount` 彻底避免截断，且通过 `OfflineFile.ParentId` 可反查归属目录 |

### 4.2 进度字段与落盘文件发现

| 项目 | 实测结果 | 结论 |
|---|---|---|
| 任务出现延迟与 Hash | 提交后 1s 内即可查到；`OfflineFile.InfoHash` 为小写 40 位 hex（与 `extractHash` 一致） | 匹配方式稳定 |
| 状态与进度细节 | 1.0s 时出现 **`status=OFFLINE_DOWNLOADING` 且 `done=100.0%`**，到 6.5s 才变为 **`status=OFFLINE_FINISHED`** | **必须以 `status == OFFLINE_FINISHED` 判断完成，不可看 `percendDone == 100`** |
| 115open 落盘结构 | 单文件 `.mkv` 种子被 115open 强包了一层**同名目录**（`dl/<文件名.mkv>/<文件名.mkv>`，`isDir=true`） | 与预期一致，定位的是目录再列内部文件 |
| 目录定位与 `FileId` | `OfflineFile.FileId == CloudDriveFile.Id` 成立（`matchFileId=true`），`OfflineFile.Name == CloudDriveFile.Name` 成立（`matchName=true`）；`FindFileByPath(dl + "/" + Name)` 也直接命中 `isDir=true` | 优先按 `FileId`（列 `toFolder`）或 `FindFileByPath` 精准定位；若目录已缓存过旧列表，`GetSubFiles(ForceRefresh: true)` 兜底 |
| `SyncFileChangesFromCloud` | 除 `canSyncFromCloud=false` 外，直接调用也报 `PermissionDenied ("modify system settings permission required")` | 彻底淘汰 |
| `PushMessage` | 全程下载到落盘完成共收到 **0 条事件**（`115open` 的 `eventListenerRunning=false`） | **淘汰**：离线完成不能靠 `PushMessage` 事件驱动，走 `ListAllOfflineFiles` 轮询 |

---

## 五、Stage 4：重命名、移动与冲突策略（已实测）

| API | 测试场景 | 实测结果 | 结论 |
|---|---|---|---|
| `RenameFile` | 正常改名（完整路径 + 新文件名） | `success=true`，**`resultFilePaths` 返回改名后的完整新路径** | **首选单文件改名 API** |
| `RenameFile` | 改名后立刻 `GetSubFiles(force=false)` | 立即返回新文件名 | CD2 服务端自动更新本地目录缓存，改名后无需强刷 |
| `RenameFile` | 目标名在同目录已存在 | 返回 **`grpc_code=AlreadyExists`**（`rename error: "..." already exists in "..."`） | 可通过 `codes.AlreadyExists` 精确识别重名冲突 |
| `RenameFiles` | 批量改名（全部有效） | `success=true`，`resultFilePaths=[]` | 可用，适合多文件种子一次改名 |
| `RenameFiles` | 批量改名（1 有效 + 1 不存在） | 返回 `grpc_code=NotFound`，**但非原子回滚**：前面有效的项已被实际改名 | 若使用批量改名，失败后需注意可能已部分生效；单集单文件用 `RenameFile` 更可控 |
| `MoveFile` | 目标目录不存在 | 返回 **`grpc_code=NotFound`** | 移动前先用 `CreateFolder` 确保目标目录存在（幂等 `mkdir -p`） |
| `MoveFile` | 同盘正常移动 | `success=true`，同步立即生效 | **首选移动归档 API** |
| `MoveFile` | `ConflictPolicy = Skip` | `success=true`，目标保留原文件（18B），源文件留在原处 | **115open 原生支持** |
| `MoveFile` | `ConflictPolicy = Rename` | `success=true`，目标保留原文件，新文件自动改名为 `name(1).ext` | **115open 原生支持** |
| `MoveFile` | `ConflictPolicy = Overwrite` | `success=true`，目标原文件被直接覆盖替换为新文件（30B） | **115open 原生支持**（洗版/覆盖直接可用） |
| `DeleteFiles` | 批量删除文件 | `success=true` | 正常可用 |
| `GetMergeTasks` | 查询合并任务 | 需 `get transfer tasks` 权限；同盘普通移动本身是同步完成的，无需依赖 | 非必需 |

---

## 六、最终 API 选型汇总（115open 最优组合）

基于 Stage 0 ~ Stage 4 全量实测，剔除不支持/有坑/高权限的接口，**`CloudDriveDownloader` 最终推荐只依赖以下 8 个核心 RPC**：

| 功能 | 选定 API | 关键用法要点 |
|---|---|---|
| 启动自检 & 账号解析 | `FindFileByPath` | 校验 `SavePath` 已存在（不自动创建，需用户预先手动建好目录）、`isDir=true`、`readOnly=false`、`canOfflineDownload=true`；直接从 `CloudDriveFile.CloudAPI` 取 `cloudName` 与 `userName`（`cloudAccountId`），**不再强依赖 `GetAllCloudApis`**（仅可选尝试 `GetCloudAPIConfig` 读 QPS） |
| 确保目录存在 | `CreateFolder` | 服务端原生 `mkdir -p` 且幂等；`Add` 采用乐观模式（遇 `NotFound` 再补调重试），`Move` 低频调用直接先建目录 |
| 发送种子下载 | `AddOfflineFiles` | 逐条提交（不要换行批量拼接），Hybrid/V1 磁力均可直接传，附带 `CheckFolderAfterSecs`；遇 `codes.NotFound` 自动 `CreateFolder` 后重试一次，其余如 `10008`（重复任务）/ `10004`（无效链接）直接返回 |
| 查询下载进度 | `ListAllOfflineFiles` | `page` 从 `1` 开始按 `pageCount` 翻页遍历，跨目录无遗漏、无截断；**必须以 `status == OFFLINE_FINISHED` 判完成**（不可看 `percendDone == 100`） |
| 获取落盘文件 | `GetSubFiles(ForceRefresh: true)` + `FindFileByPath` | 115open 会为单文件强包同名目录，且 `OfflineFile.FileId == CloudDriveFile.Id`；目录缓存默认不过期（`dirCacheTTL=0`），查新落盘内容用 `ForceRefresh: true`；目标条目未找到时直接返回错误暴露问题，不做未实测确认的延迟兜底 |
| 重命名 | `RenameFile` | 传完整虚拟路径 + 新文件名，返回新完整路径；同名冲突通过 `codes.AlreadyExists` 识别 |
| 移动与覆盖 | `MoveFile` | 先 `CreateFolder` 保证目标目录存在，再 `MoveFile` 并利用原生 `ConflictPolicy`（`Overwrite` / `Rename` / `Skip`）处理同名冲突 |
| 清理空目录 / 离线记录 | `GetFileDetailProperties` + `DeleteFile` + `RemoveOfflineFiles` | `GetFileDetailProperties` O(1) 判空目录（`files==0 && folders==0`），`DeleteFile` 删空目录，`RemoveOfflineFiles(DeleteFiles: false)` 按需清理离线任务记录 |

### 生产环境最小 Token 权限清单
- **文件权限**：`List`、`Create Folder`、`Rename`、`Move`、`Delete`、`View Properties`（仅判空目录需要）
- **离线权限**：`Add Offline Download`、`List Offline Downloads`、`Modify Offline Downloads`（仅 `Delete` 删任务时需要）
- **无需勾选**：`Write`、`Create File`、`Get Cloud APIs`（可选）、`Push Message`、`Modify System Settings`、`Token Management`、`Get Transfer Tasks`
