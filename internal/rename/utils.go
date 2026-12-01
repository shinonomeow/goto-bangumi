package rename

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"goto-bangumi/internal/model"
	"goto-bangumi/internal/parser"
)

func (r *Renamer) getBangumi(ctx context.Context, torrent *model.Torrent) (*model.Bangumi, error) {
	// 从 download 列表中找到对应种子的下载目录信息
	torrents, err := r.downloader.ListTorrents(ctx)
	if err != nil {
		slog.Error("[rename] Failed to list torrents", "name", torrent.Name, "error", err)
		return nil, err
	}
	var downloadInfo *model.TorrentDownloadInfo
	for _, item := range torrents {
		if strings.EqualFold(item.Hash, torrent.DownloadUID) {
			downloadInfo = item
			break
		}
	}
	if downloadInfo == nil {
		slog.Error("[rename] Torrent not found in downloader list", "name", torrent.Name, "duid", torrent.DownloadUID)
		return nil, fmt.Errorf("torrent not found: %s", torrent.DownloadUID)
	}
	savePath := downloadInfo.SavePath
	// 从 savePath 提取出 bangumi 的名字和季度 以及 可能存在的年份 组成为 savePath/BangumiName (Year)/Season \d
	// 首先提取一个相对路径, 拿到最后的 BangumiName (Year)/Season \d, 以 downloader.SavePath 为基准
	relativePath, err := filepath.Rel(r.downloader.SavePath, savePath)
	if err != nil {
		slog.Error("[rename] Failed to get relative path", "name", torrent.Name, "path", savePath, "error", err)
		return nil, err
	}
	pathInfo := parser.ParsePath(relativePath)
	// 不解析非标准的路径
	if pathInfo == nil {
		slog.Error("[rename] Failed to parse path info", "name", torrent.Name, "relativePath", relativePath)
		return nil, fmt.Errorf("failed to parse path info")
	}
	// 去数据库中查找 bangumi 信息
	var bangumi *model.Bangumi
	if r.db != nil {
		var err error
		bangumi, err = r.db.GetBangumiByOfficialTitle(pathInfo.BangumiName)
		if err != nil {
			slog.Debug("[rename] Failed to get bangumi from database", "name", torrent.Name, "bangumiName", pathInfo.BangumiName, "error", err)
			// 如果没有找到的话,就新建一个 bangumi
			bangumi = nil
		}
	}
	if bangumi == nil {
		// 如果没有找到的话,就新建一个 bangumi
		bangumi = &model.Bangumi{
			OfficialTitle: pathInfo.BangumiName,
			Season:        pathInfo.SeasonNumber,
			Year:          pathInfo.Year,
		}
	}
	return bangumi, nil
}

// GenPath 生成新的文件路径,形如 败犬女主太多了 (2024) S01E02 - Ani.mp4
func GenPath(torrentName string, bangumi *model.Bangumi) (*model.EpisodeMetadata, string) {
	metaInfo := parser.ParseTitle(torrentName)
	newPath := genPathWithMeta(torrentName, metaInfo, bangumi)
	if newPath == "" {
		return nil, ""
	}
	return metaInfo, newPath
}

// genPathWithMeta 根据已解析的元数据生成重命名后的目标文件名
func genPathWithMeta(torrentName string, metaInfo *model.EpisodeMetadata, bangumi *model.Bangumi) string {
	if metaInfo == nil || !metaInfo.HasEpisode() {
		slog.Error("[rename] Failed to parse episode from torrent name", "torrentName", torrentName)
		return ""
	}
	episode := metaInfo.Episode

	// offset, 默认是0
	episode += bangumi.Offset

	// 获取文件扩展名
	ext := filepath.Ext(torrentName)

	// 构建基本路径: OfficialTitle
	newPath := bangumi.OfficialTitle

	// 添加年份 (如果配置启用且存在)
	if renameConfig.Year && bangumi.Year != "" {
		newPath += fmt.Sprintf(" (%s)", bangumi.Year)
	}

	// 添加季度和集数: S01E02
	newPath += fmt.Sprintf(" S%02dE%02d", bangumi.Season, episode)

	// 添加字幕组信息 (如果配置启用且存在)
	if renameConfig.Group && metaInfo.Group != "" {
		newPath += fmt.Sprintf(" - %s", metaInfo.Group)
	}

	// 添加文件扩展名
	newPath += ext
	// TODO: 字幕文件还要加 chs, cht 等标识
	return newPath
}
