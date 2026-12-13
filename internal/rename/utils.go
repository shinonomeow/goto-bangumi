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

func (r *Renamer) getAnime(ctx context.Context, torrent *model.Torrent) (*model.Anime, error) {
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
	// 从 savePath 提取出番剧的名字和季度 以及 可能存在的年份 组成为 savePath/AnimeTitle (Year)/Season \d
	// 首先提取一个相对路径, 拿到最后的 AnimeTitle (Year)/Season \d, 以 downloader.SavePath 为基准
	relativePath, err := filepath.Rel(r.downloader.SavePath, savePath)
	if err != nil {
		return nil, fmt.Errorf("resolve relative path for %s (path=%s): %w", torrent.Name, savePath, err)
	}
	pathInfo, err := parser.ParsePath(relativePath)
	// 不解析非标准的路径
	if err != nil {
		return nil, fmt.Errorf("parse path info failed for %s (relativePath=%s): %w", torrent.Name, relativePath, err)
	}
	// 去数据库中查找 Anime 信息
	var anime *model.Anime
	if r.db != nil {
		anime, err = r.db.Anime.GetByTitle(ctx, pathInfo.BangumiName, pathInfo.SeasonNumber)
		if err != nil {
			slog.Debug("[rename] Failed to get anime from database", "name", torrent.Name, "animeName", pathInfo.BangumiName, "error", err)
			anime = nil
		}
	}
	if anime == nil {
		// 如果数据库中没有对应档案，基于路径解析结果构造临时 Anime
		anime = &model.Anime{
			Title:  pathInfo.BangumiName,
			Season: pathInfo.SeasonNumber,
			Year:   pathInfo.Year,
		}
	}
	return anime, nil
}

// GenPath 生成新的文件路径,形如 败犬女主太多了 (2024) S01E02 - ANi.mp4
func GenPath(torrentName string, anime *model.Anime, offset int) (parser.TitleMeta, string) {
	metaInfo := parser.ParseTitle(torrentName)
	newPath, _ := genPathWithMeta(torrentName, metaInfo, anime, offset)
	if newPath == "" {
		return parser.TitleMeta{}, ""
	}
	return metaInfo, newPath
}

// genPathWithMeta 根据已解析的元数据与规则偏移量生成重命名后的目标文件名及应用偏移后的标准集数
func genPathWithMeta(torrentName string, metaInfo parser.TitleMeta, anime *model.Anime, offset int) (string, int) {
	if !metaInfo.HasEpisode() {
		slog.Error("[rename] Failed to parse episode from torrent name", "torrentName", torrentName)
		return "", 0
	}
	episode := metaInfo.Episode + offset
	if episode <= 0 {
		slog.Error("[rename] Invalid episode after applying offset", "torrentName", torrentName, "rawEpisode", metaInfo.Episode, "offset", offset)
		return "", 0
	}

	// 获取文件扩展名
	ext := filepath.Ext(torrentName)

	// 构建基本路径: EffectiveTitle（优先取用户自定义标题）
	newPath := anime.EffectiveTitle()

	// 添加年份 (如果配置启用且存在)
	if renameConfig.Year && anime.Year != "" {
		newPath += fmt.Sprintf(" (%s)", anime.Year)
	}

	// 添加季度和集数: S01E02
	newPath += fmt.Sprintf(" S%02dE%02d", anime.EffectiveSeason(), episode)

	// 添加字幕组信息 (如果配置启用且存在)
	if renameConfig.Group && metaInfo.Group != "" {
		newPath += fmt.Sprintf(" - %s", metaInfo.Group)
	}

	// 添加文件扩展名
	newPath += ext
	// TODO: 字幕文件还要加 chs, cht 等标识
	return newPath, episode
}
