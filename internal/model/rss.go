package model

import "time"

// ScopeBangumiSubgroup 单番单组收敛层级标识（与 internal/rss.ScopeBangumiSubgroup 对应）。
const ScopeBangumiSubgroup = "bangumi_subgroup"

// RSSFeed RSS 订阅源表模型（对应 rss_feeds 表）。
// 只负责管理“从哪里拉种子”、源级粗过滤与最近一次抓取状态。
type RSSFeed struct {
	ID            uint       `gorm:"primaryKey;autoIncrement;column:id" json:"id"`
	Name          string     `gorm:"not null;default:'';column:name" json:"name"`
	URL           string     `gorm:"not null;uniqueIndex;column:url" json:"url"`
	Source        string     `gorm:"not null;default:'';column:source" json:"source"`
	Scope         string     `gorm:"not null;default:'';column:scope" json:"scope"`
	Parser        string     `gorm:"not null;default:'tmdb';column:parser" json:"parser"`
	IncludeFilter string     `gorm:"not null;default:'';column:include_filter" json:"include_filter"`
	ExcludeFilter string     `gorm:"not null;default:'';column:exclude_filter" json:"exclude_filter"`
	Enabled       bool       `gorm:"not null;default:true;index;column:enabled" json:"enabled"`
	LastFetchedAt *time.Time `gorm:"column:last_fetched_at" json:"last_fetched_at,omitempty"`
	LastError     string     `gorm:"not null;default:'';column:last_error" json:"last_error,omitempty"`
	CreatedAt     time.Time  `gorm:"autoCreateTime;column:created_at" json:"created_at"`
	UpdatedAt     time.Time  `gorm:"autoUpdateTime;column:updated_at" json:"updated_at"`
}

// TableName 指定 GORM 表名为 rss_feeds。
func (RSSFeed) TableName() string {
	return "rss_feeds"
}

// IsAggregate 报告该订阅源是否为聚合类（仅明确为单番单组时返回 false，其余默认返回 true）。
func (f *RSSFeed) IsAggregate() bool {
	if f == nil {
		return true
	}
	return f.Scope != ScopeBangumiSubgroup
}
