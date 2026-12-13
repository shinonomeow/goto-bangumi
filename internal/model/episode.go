package model

import "time"

// Episode 番剧单集档案与落盘进度表模型。
// 既可由外部元数据预写入放送计划（支撑日历与缺集检查），也在重命名/下载完成时落盘记录实际拥有的单集文件。
type Episode struct {
	ID         uint      `gorm:"primaryKey;autoIncrement;column:id" json:"id"`
	AnimeID    uint      `gorm:"not null;uniqueIndex:idx_anime_episode,priority:1;column:anime_id" json:"anime_id"`
	IsSpecial  bool      `gorm:"not null;default:false;uniqueIndex:idx_anime_episode,priority:2;column:is_special" json:"is_special"`
	Number     int       `gorm:"not null;uniqueIndex:idx_anime_episode,priority:3;column:number" json:"number"`
	Title      string    `gorm:"not null;default:'';column:title" json:"title"`
	AirDate    string    `gorm:"not null;default:'';column:air_date" json:"air_date"`
	Downloaded bool      `gorm:"not null;default:false;index;column:downloaded" json:"downloaded"`
	Version    int       `gorm:"not null;default:1;column:version" json:"version"`
	TorrentID  *uint     `gorm:"index;column:torrent_id" json:"torrent_id,omitempty"`
	FilePath   string    `gorm:"not null;default:'';column:file_path" json:"file_path"`
	CreatedAt  time.Time `gorm:"autoCreateTime;column:created_at" json:"created_at"`
	UpdatedAt  time.Time `gorm:"autoUpdateTime;column:updated_at" json:"updated_at"`

	// GORM 关联对象
	Anime   *Anime   `gorm:"foreignKey:AnimeID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE" json:"-"`
	Torrent *Torrent `gorm:"foreignKey:TorrentID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL" json:"-"`
}

// TableName 指定 GORM 表名为 episodes。
func (Episode) TableName() string {
	return "episodes"
}
