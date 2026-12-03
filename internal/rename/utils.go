package rename

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"goto-bangumi/internal/download"
	"goto-bangumi/internal/model"
	"goto-bangumi/internal/parser"
)

func (r *Renamer) getBangumi(ctx context.Context, torrent *model.Torrent) (*model.Bangumi, error) {
	// 从 download 列表中找到对应种子的下载目录信息
	torrents, err := r.downloader.ListTorrents(ctx)
	if err != nil {
		return nil, fmt.Errorf("list torrents for %s: %w", torrent.Name, err)
	}
	var downloadInfo *download.TorrentDownloadInfo
	for _, item := range torrents {
		if strings.EqualFold(item.Hash, torrent.DownloadUID) {
			downloadInfo = item
			break
		}
	}
	if downloadInfo == nil {
		return nil, fmt.Errorf("torrent %s (duid=%s) not found in downloader list", torrent.Name, torrent.DownloadUID)
	}
	savePath := downloadInfo.SavePath
	// 从 savePath 提取出 bangumi 的名字和季度 以及 可能存在的年份 组成为 savePath/BangumiName (Year)/Season \d
	// 首先提取一个相对路径, 拿到最后的 BangumiName (Year)/Season \d, 以 downloader.SavePath 为基准
	relativePath, err := filepath.Rel(r.downloader.SavePath, savePath)
	if err != nil {
		return nil, fmt.Errorf("resolve relative path for %s (path=%s): %w", torrent.Name, savePath, err)
	}
	pathInfo, err := parser.ParsePath(relativePath)
	// 不解析非标准的路径
	if err != nil {
		return nil, fmt.Errorf("parse path info failed for %s (relativePath=%s): %w", torrent.Name, relativePath, err)
	}
	// 去数据库中查找 bangumi 信息
	var bangumi *model.Bangumi
	if r.db != nil {
		var err error
		bangumi, err = r.db.Bangumi.GetByOfficialTitle(pathInfo.BangumiName)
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
