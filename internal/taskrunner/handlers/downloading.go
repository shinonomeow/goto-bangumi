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
	networkRetryInterval = 30 * time.Second
	checkMissInterval    = 5 * time.Second
	missingRetryInterval = 10 * time.Second
	defaultPollInterval  = 15 * time.Second
	qbInfiniteETA        = 8640000
	maxCheckMisses       = 6
	maxMissingMisses     = 3
)

// NewDownloadingHandler 创建批量检查与下载监控处理器。
// 每轮只调用一次 dl.ListTorrents 获取全量状态列表，统一完成：
//   - 未确认 DUID 的任务：用候选 Guids 匹配真实 DownloadUID 并落库（秒传完成可当轮直接推进）
//   - 已确认 DUID 的任务：跟踪完成 / 失败 / 超时 / 列表缺失状态，各任务返回建议 PollAfter 由 Runner 取最小值调度下轮
func NewDownloadingHandler(db *database.DB, dl *download.DownloadClient) taskrunner.BatchPhaseFunc {
	return func(ctx context.Context, tasks []*model.Task) map[*model.Task]taskrunner.PhaseResult {
		results := make(map[*model.Task]taskrunner.PhaseResult, len(tasks))

		// 每轮统一拉取一次下载器列表
		torrents, err := dl.ListTorrents(ctx)
		if err != nil {
			if apperrors.IsNetworkError(err) {
				slog.Warn("[downloading handler] 批量获取种子列表失败，稍后重试", "error", err)
				for _, task := range tasks {
					results[task] = taskrunner.PhaseResult{PollAfter: networkRetryInterval}
				}
				return results
			}
			wrapped := fmt.Errorf("list torrents: %w", err)
			for _, task := range tasks {
				results[task] = taskrunner.PhaseResult{Err: wrapped}
			}
			return results
		}

		byHash := buildTorrentIndex(torrents)

		for _, task := range tasks {
			if ctx.Err() != nil {
				return results
			}
			if task.Ctx != nil && task.Ctx.Err() != nil {
				continue
			}

			var info *model.TorrentDownloadInfo

			// 1. 尚未确认真实 DownloadUID：用候选 Guids 从列表中匹配
			if task.Torrent.DownloadUID == "" {
				for _, guid := range task.Guids {
					if matched, ok := byHash[strings.ToLower(guid)]; ok {
						info = matched
						break
					}
				}
				if info == nil {
					task.RetryCount++
					if task.RetryCount >= maxCheckMisses {
						_ = db.AddTorrentError(ctx, task.Torrent.Link)
						results[task] = taskrunner.PhaseResult{
							Err: fmt.Errorf("torrent not found in downloader after %d attempts (guids=%v)", task.RetryCount, task.Guids),
						}
						continue
					}
					slog.Debug("[downloading handler] 尚未在下载器列表中找到种子，稍后重试",
						"torrent", task.Torrent.Name,
						"attempt", task.RetryCount)
					results[task] = taskrunner.PhaseResult{PollAfter: checkMissInterval}
					continue
				}

				trueID := info.Hash
				task.Torrent.DownloadUID = trueID
				task.RetryCount = 0
				if err := db.AddTorrentDUID(ctx, task.Torrent.Link, trueID); err != nil {
					results[task] = taskrunner.PhaseResult{Err: fmt.Errorf("update torrent duid: %w", err)}
					continue
				}
				slog.Debug("[downloading handler] 确认入列并获取到真实 DUID",
					"torrent", task.Torrent.Name,
					"duid", trueID)
			}

			// 2. 已确认 DownloadUID：检查超时与下载状态（刚确认的秒传任务也会在此直接结算）
			if !task.StartTime.IsZero() && time.Since(task.StartTime) > downloadTimeout {
				_ = db.AddTorrentError(ctx, task.Torrent.Link)
				results[task] = taskrunner.PhaseResult{
					Err: fmt.Errorf("download timeout after %s (duid=%s)", time.Since(task.StartTime).Round(time.Second), task.Torrent.DownloadUID),
				}
				continue
			}

			if info == nil {
				info = byHash[strings.ToLower(task.Torrent.DownloadUID)]
			}
			if info == nil {
				task.RetryCount++
				if task.RetryCount >= maxMissingMisses {
					_ = db.AddTorrentError(ctx, task.Torrent.Link)
					results[task] = taskrunner.PhaseResult{
						Err: fmt.Errorf("torrent missing from downloader after %d checks (duid=%s)", task.RetryCount, task.Torrent.DownloadUID),
					}
					continue
				}
				slog.Debug("[downloading handler] 种子暂未出现在下载器列表中，稍后重试",
					"torrent", task.Torrent.Name,
					"duid", task.Torrent.DownloadUID,
					"attempt", task.RetryCount)
				results[task] = taskrunner.PhaseResult{PollAfter: missingRetryInterval}
				continue
			}

			task.RetryCount = 0

			switch info.Status {
			case model.DownloadStatusCompleted:
				task.Torrent.Downloaded = model.DownloadDone
				if err := db.AddTorrentDownload(ctx, task.Torrent.Link); err != nil {
					results[task] = taskrunner.PhaseResult{Err: fmt.Errorf("update torrent downloaded: %w", err)}
					continue
				}
				slog.Info("[downloading handler] 下载完成",
					"torrent", task.Torrent.Name,
					"duid", task.Torrent.DownloadUID)
				results[task] = taskrunner.PhaseResult{} // 成功，推进到 PhaseRenaming

			case model.DownloadStatusError:
				_ = db.AddTorrentError(ctx, task.Torrent.Link)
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
func buildTorrentIndex(torrents []*model.TorrentDownloadInfo) map[string]*model.TorrentDownloadInfo {
	index := make(map[string]*model.TorrentDownloadInfo, len(torrents)*2)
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
