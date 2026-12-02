package handlers

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/database"
	"goto-bangumi/internal/download"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/taskrunner"
)

const (
	downloadTimeout      = 4 * time.Hour
	missingRetryInterval = 5 * time.Second
	defaultPollInterval  = 15 * time.Second
	qbInfiniteETA        = 8640000
	maxMissingMisses     = 6
)

// listRetry 批量获取下载器列表的重试策略（约 10 分钟内连续失败才终止，4h 下载超时另行兜底）
var listRetry = retryPolicy{Max: 20, Delay: 30 * time.Second}

// NewDownloadingHandler 创建批量下载监控处理器。
// 每轮只调用一次 dl.ListTorrents 获取全量状态列表，按 DownloadUID 统一匹配：
//   - 若下载器返回的主 Hash 与本地记录不同（例如 qBittorrent 对 Hybrid 种子取截断 v2），顺手同步更新 DownloadUID
//   - 跟踪完成（含秒传单轮直推）/ 失败 / 超时 / 列表缺失状态，各任务返回建议 PollAfter 由 Runner 取最小值调度下轮
func NewDownloadingHandler(db *database.DB, dl *download.DownloadClient) taskrunner.BatchPhaseFunc {
	return func(ctx context.Context, tasks []*taskrunner.Task) map[*taskrunner.Task]taskrunner.PhaseResult {
		results := make(map[*taskrunner.Task]taskrunner.PhaseResult, len(tasks))

		// 每轮统一拉取一次下载器列表
		torrents, err := dl.ListTorrents(ctx)
		if err != nil {
			// 暂时性错误按各任务各自的连续失败次数有限次重试，超过次数或不可重试时终止
			for _, task := range tasks {
				results[task] = listRetry.handle(task, "list torrents", err)
			}
			return results
		}

		byHash := buildTorrentIndex(torrents)

		for _, task := range tasks {
			if ctx.Err() != nil {
				return results
			}

			if !task.StartTime.IsZero() && time.Since(task.StartTime) > downloadTimeout {
				_ = db.Torrent.AddError(ctx, task.Torrent.Link)
				results[task] = taskrunner.PhaseResult{
					Err: fmt.Errorf("download timeout after %s (duid=%s)", time.Since(task.StartTime).Round(time.Second), task.Torrent.DownloadUID),
				}
				continue
			}

			// 列表拉取成功，清零连续可重试错误计数
			task.RetryCount = 0

			info := byHash[strings.ToLower(task.Torrent.DownloadUID)]
			if info == nil {
				task.MissingCount++
				if task.MissingCount >= maxMissingMisses {
					_ = db.Torrent.AddError(ctx, task.Torrent.Link)
					results[task] = taskrunner.PhaseResult{
						Err: apperrors.Mark(fmt.Errorf("torrent missing from downloader after %d checks (duid=%s)", task.MissingCount, task.Torrent.DownloadUID), apperrors.ErrNotFound),
					}
					continue
				}
				slog.Debug("[downloading handler] 种子暂未出现在下载器列表中，稍后重试",
					"torrent", task.Torrent.Name,
					"duid", task.Torrent.DownloadUID,
					"attempt", task.MissingCount)
				results[task] = taskrunner.PhaseResult{PollAfter: missingRetryInterval}
				continue
			}

			task.MissingCount = 0

			// 若下载器认定的主 Hash 与 Add 时记录的不同（如 qBittorrent Hybrid 种子取截断 v2），同步修正
			if !strings.EqualFold(info.Hash, task.Torrent.DownloadUID) {
				task.Torrent.DownloadUID = info.Hash
				if err := db.Torrent.AddDUID(ctx, task.Torrent.Link, info.Hash); err != nil {
					results[task] = taskrunner.PhaseResult{Err: fmt.Errorf("update torrent duid: %w", err)}
					continue
				}
				slog.Debug("[downloading handler] 修正下载器主 DUID",
					"torrent", task.Torrent.Name,
					"duid", info.Hash)
			}

			switch info.Status {
			case download.DownloadStatusCompleted:
				task.Torrent.Downloaded = model.DownloadDone
				if err := db.Torrent.AddDownload(ctx, task.Torrent.Link); err != nil {
					results[task] = taskrunner.PhaseResult{Err: fmt.Errorf("update torrent downloaded: %w", err)}
					continue
				}
				slog.Info("[downloading handler] 下载完成",
					"torrent", task.Torrent.Name,
					"duid", task.Torrent.DownloadUID)
				results[task] = taskrunner.PhaseResult{} // 成功，推进到 PhaseRenaming

			case download.DownloadStatusError:
				_ = db.Torrent.AddError(ctx, task.Torrent.Link)
				results[task] = taskrunner.PhaseResult{Err: fmt.Errorf("download failed in downloader (duid=%s)", task.Torrent.DownloadUID)}

			default:
				interval := pollIntervalForETA(info.ETA)
				slog.Debug("[downloading handler] 任务下载中，等待下次批量检查",
					"torrent", task.Torrent.Name,
					"eta", info.ETA,
					"interval", interval)
				results[task] = taskrunner.PhaseResult{PollAfter: interval}
			}
		}

		return results
	}
}

// buildTorrentIndex 将下载器返回的列表按 Hash / InfoHashV1 / InfoHashV2（前 40 位）建小写索引，
// 命中后始终通过 info.Hash 获取下载器认定的真实主键。
func buildTorrentIndex(torrents []*download.TorrentDownloadInfo) map[string]*download.TorrentDownloadInfo {
	index := make(map[string]*download.TorrentDownloadInfo, len(torrents)*2)
	for _, item := range torrents {
		if h := strings.ToLower(item.Hash); h != "" {
			index[h] = item
		}
		if v1 := strings.ToLower(item.InfoHashV1); v1 != "" {
			index[v1] = item
		}
		if v2 := strings.ToLower(item.InfoHashV2); v2 != "" {
			if len(v2) > 40 {
				v2 = v2[:40]
			}
			index[v2] = item
		}
	}
	return index
}

// pollIntervalForETA 根据 ETA 计算检查间隔；无有效 ETA 时回退默认值
func pollIntervalForETA(eta int) time.Duration {
	if eta <= 0 || eta >= qbInfiniteETA {
		return defaultPollInterval
	}
	switch {
	case eta < 60:
		return 10 * time.Second
	case eta < 300:
		return 30 * time.Second
	case eta < 1800:
		return 120 * time.Second
	default:
		return 300 * time.Second
	}
}
