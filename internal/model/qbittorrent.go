package model

// QBTorrentFile qBittorrent 种子文件信息
// 对应 API: /api/v2/torrents/files
type QBTorrentFile struct {
	Availability float64 `json:"availability"` // 可用性
	Index        int     `json:"index"`        // 文件索引
	IsSeed       bool    `json:"is_seed"`      // 是否做种
	Name         string  `json:"name"`         // 文件名（包含路径）
	PieceRange   []int   `json:"piece_range"`  // 分片范围 [开始, 结束]
	Priority     int     `json:"priority"`     // 优先级（0=不下载, 1=正常, 6=高, 7=最高）
	Progress     float64 `json:"progress"`     // 下载进度 (0-1)
	Size         int64   `json:"size"`         // 文件大小（字节）
}

// QBTorrentInfo qBittorrent 种子列表项信息
// 对应 API: /api/v2/torrents/info
type QBTorrentInfo struct {
	Hash         string  `json:"hash"`          // 种子唯一标识（v1 或截取后的 v2 hash）
	InfoHashV1   string  `json:"infohash_v1"`   // BitTorrent v1 info hash
	InfoHashV2   string  `json:"infohash_v2"`   // BitTorrent v2 info hash
	Name         string  `json:"name"`          // 种子名称
	SavePath     string  `json:"save_path"`     // 保存路径
	State        string  `json:"state"`         // 种子状态（downloading, uploading, error, missingFiles 等）
	Progress     float64 `json:"progress"`      // 下载进度 (0-1)
	Eta          int64   `json:"eta"`           // 预计剩余时间（秒，8640000 表示无穷大）
	CompletionOn int64   `json:"completion_on"` // 完成时间（Unix 时间戳，-1 或 <=0 表示未完成）
	Category     string  `json:"category"`      // 分类
	Tags         string  `json:"tags"`          // 标签
	Size         int64   `json:"size"`          // 选中文件总大小（字节）
}
