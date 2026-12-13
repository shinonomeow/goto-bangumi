package model

import (
	"strings"
	"time"
)

// Subscription 追番规则表模型（把“用户怎么追”从客观番剧季 Anime 中解耦出来）。
// 同一部 Anime 下可按字幕组（Subgroup）挂载多条追番规则，各自维护独立的集数偏移（Offset）、
// 过滤正则、启用开关与自定义保存路径，共享同一个 Anime 媒体目录与单集进度。
type Subscription struct {
	ID            uint      `gorm:"primaryKey;autoIncrement;column:id" json:"id"`
	AnimeID       uint      `gorm:"not null;uniqueIndex:idx_anime_subgroup,priority:1;column:anime_id" json:"anime_id"`
	RSSID         *uint     `gorm:"index;column:rss_id" json:"rss_id,omitempty"`
	Subgroup      string    `gorm:"not null;default:'';uniqueIndex:idx_anime_subgroup,priority:2;column:subgroup" json:"subgroup"`
	Offset        int       `gorm:"not null;default:0;column:offset" json:"offset"`
	IncludeFilter string    `gorm:"not null;default:'';column:include_filter" json:"include_filter"`
	ExcludeFilter string    `gorm:"not null;default:'';column:exclude_filter" json:"exclude_filter"`
	SavePath      string    `gorm:"not null;default:'';column:save_path" json:"save_path"`
	EpsCollect    bool      `gorm:"not null;default:false;column:eps_collect" json:"eps_collect"`
	Enabled       bool      `gorm:"not null;default:true;index;column:enabled" json:"enabled"`
	Resolution    string    `gorm:"not null;default:'';column:resolution" json:"resolution,omitempty"`
	Subtitle      string    `gorm:"not null;default:'';column:subtitle" json:"subtitle,omitempty"`
	SourceTag     string    `gorm:"not null;default:'';column:source_tag" json:"source_tag,omitempty"`
	CreatedAt     time.Time `gorm:"autoCreateTime;column:created_at" json:"created_at"`
	UpdatedAt     time.Time `gorm:"autoUpdateTime;column:updated_at" json:"updated_at"`

	// GORM 关联对象
	Anime   *Anime   `gorm:"foreignKey:AnimeID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE" json:"-"`
	RSSFeed *RSSFeed `gorm:"foreignKey:RSSID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:SET NULL" json:"-"`
}

// TableName 指定 GORM 表名为 subscriptions。
func (Subscription) TableName() string {
	return "subscriptions"
}

// EffectiveSavePath 返回生效的下载保存相对路径（优先取规则自定义路径，为空时按 Anime 默认规则生成）。
func (s *Subscription) EffectiveSavePath(anime *Anime) string {
	if s != nil {
		if custom := strings.TrimSpace(s.SavePath); custom != "" {
			return custom
		}
		if anime == nil {
			anime = s.Anime
		}
	}
	if anime != nil {
		return anime.SavePath()
	}
	return ""
}
