// Package database 提供数据库连接和操作功能
package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// 查询记录不存在时统一返回带 apperrors.ErrNotFound 标签的错误，
// 上层应使用 errors.Is(err, apperrors.ErrNotFound) 判断而非直接依赖 gorm。
// 转换由 registerErrorCallbacks 在 gorm 查询回调中集中完成，各查询方法无需逐个处理。

// registerErrorCallbacks 注册 gorm 回调，把 gorm.ErrRecordNotFound 标记为 apperrors.ErrNotFound。
// 原始 gorm 错误保留在链中，gorm 内部（如 FirstOrCreate）对 ErrRecordNotFound 的判断不受影响。
func registerErrorCallbacks(gormDB *gorm.DB) error {
	return gormDB.Callback().Query().After("gorm:query").Register("apperrors:not_found", func(tx *gorm.DB) {
		if errors.Is(tx.Error, gorm.ErrRecordNotFound) && !errors.Is(tx.Error, apperrors.ErrNotFound) {
			tx.Error = apperrors.Mark(tx.Error, apperrors.ErrNotFound)
		}
	})
}

// DB 数据库连接包装，按领域暴露子操作对象。
type DB struct {
	gorm    *gorm.DB
	Torrent *TorrentDB
	Bangumi *BangumiDB
	RSS     *RSSDB
}

func newDB(gormDB *gorm.DB) *DB {
	return &DB{
		gorm:    gormDB,
		Torrent: &TorrentDB{gorm: gormDB},
		Bangumi: &BangumiDB{gorm: gormDB},
		RSS:     &RSSDB{gorm: gormDB},
	}
}

// NewDB 创建数据库连接
// dsn 为 nil 时使用默认路径，传入 ":memory:" 可创建内存数据库
func NewDB(dsn *string) (*DB, error) {
	// 打开数据库连接，使用简单配置
	path := filepath.Join("./data/data.db")
	if dsn != nil {
		path = *dsn
	}
	gormDB, err := gorm.Open(sqlite.Open(path), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil, err
	}
	if sqlDB, err := gormDB.DB(); err == nil {
		if path == ":memory:" {
			// SQLite 内存库按连接隔离，必须限制单连接以避免多协程访问到空白内存库
			sqlDB.SetMaxOpenConns(1)
		} else {
			// 文件库启用 WAL 与忙等待，避免流水线多阶段并发读写触发 SQLITE_BUSY
			gormDB.Exec("PRAGMA busy_timeout = 5000;")
			gormDB.Exec("PRAGMA journal_mode = WAL;")
		}
	}
	if err := registerErrorCallbacks(gormDB); err != nil {
		return nil, fmt.Errorf("register gorm callbacks: %w", err)
	}

	slog.Info("数据库连接成功", slog.String("path", path))
	// 自动迁移模型
	// 注意：迁移顺序很重要，基础表（无外键依赖）应该先迁移
	// 1. 首先迁移独立的基础表
	// 2. 然后迁移有外键关联的表
	if err := gormDB.AutoMigrate(
		// 基础表（无外键依赖）
		&model.MikanItem{},
		&model.TmdbItem{},
		&model.EpisodeMetadata{},
		&model.RSSItem{},

		// 有外键依赖的表
		&model.Bangumi{}, // 依赖 MikanItem, TmdbItem，多对多关联 BangumiParse
		&model.Torrent{}, // 依赖 Bangumi, BangumiParse
	); err != nil {
		fmt.Println("Error migrating database:", err)
		return nil, err
	}

	return newDB(gormDB), nil
}

// Close 关闭数据库连接
func (db *DB) Close() error {
	sqlDB, err := db.gorm.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// Transaction 在事务中执行 fn，回调内的 tx 与外层 DB 具有相同的领域子对象结构。
func (db *DB) Transaction(ctx context.Context, fn func(tx *DB) error) error {
	return db.gorm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return fn(newDB(tx))
	})
}

// ============ Mikan 关联方法 ============

// CreateMikanItem 创建或更新 Mikan 项
func (db *DB) CreateMikanItem(ctx context.Context, item *model.MikanItem) error {
	return db.gorm.WithContext(ctx).Save(item).Error
}

// GetMikanItemByID 根据 MikanID 获取 Mikan 项
func (db *DB) GetMikanItemByID(ctx context.Context, mikanID int) (*model.MikanItem, error) {
	var item model.MikanItem
	err := db.gorm.WithContext(ctx).Where("mikan_id = ?", mikanID).First(&item).Error
	if err != nil {
		return nil, err
	}
	return &item, nil
}

// GetBangumisByMikanID 根据 MikanID 查找所有关联的 Bangumi
func (db *DB) GetBangumisByMikanID(ctx context.Context, mikanID int) ([]*model.Bangumi, error) {
	var bangumis []*model.Bangumi
	err := db.gorm.WithContext(ctx).Where("mikan_id = ?", mikanID).Find(&bangumis).Error
	return bangumis, err
}

// UpdateBangumiMikan 更新 Bangumi 的 Mikan 关联
func (db *DB) UpdateBangumiMikan(ctx context.Context, bangumiID uint, mikanID int) error {
	return db.gorm.WithContext(ctx).Model(&model.Bangumi{}).
		Where("id = ?", bangumiID).
		Update("mikan_id", mikanID).Error
}

// RemoveBangumiMikan 移除 Bangumi 的 Mikan 关联
func (db *DB) RemoveBangumiMikan(ctx context.Context, bangumiID uint) error {
	return db.gorm.WithContext(ctx).Model(&model.Bangumi{}).
		Where("id = ?", bangumiID).
		Update("mikan_id", nil).Error
}

// ============ TMDB 关联方法 ============

// CreateTmdbItem 创建或更新 TMDB 项
func (db *DB) CreateTmdbItem(ctx context.Context, item *model.TmdbItem) error {
	return db.gorm.WithContext(ctx).Save(item).Error
}

// GetTmdbItemByID 根据 TmdbID 获取 TMDB 项
func (db *DB) GetTmdbItemByID(ctx context.Context, tmdbID int) (*model.TmdbItem, error) {
	var item model.TmdbItem
	err := db.gorm.WithContext(ctx).Where("tmdb_id = ?", tmdbID).First(&item).Error
	if err != nil {
		return nil, err
	}
	return &item, nil
}

// GetBangumisByTmdbID 根据 TmdbID 查找所有关联的 Bangumi
func (db *DB) GetBangumisByTmdbID(ctx context.Context, tmdbID int) ([]*model.Bangumi, error) {
	var bangumis []*model.Bangumi
	err := db.gorm.WithContext(ctx).Where("tmdb_id = ?", tmdbID).Find(&bangumis).Error
	return bangumis, err
}

// UpdateBangumiTmdb 更新 Bangumi 的 TMDB 关联
func (db *DB) UpdateBangumiTmdb(ctx context.Context, bangumiID uint, tmdbID int) error {
	return db.gorm.WithContext(ctx).Model(&model.Bangumi{}).
		Where("id = ?", bangumiID).
		Update("tmdb_id", tmdbID).Error
}

// RemoveBangumiTmdb 移除 Bangumi 的 TMDB 关联
func (db *DB) RemoveBangumiTmdb(ctx context.Context, bangumiID uint) error {
	return db.gorm.WithContext(ctx).Model(&model.Bangumi{}).
		Where("id = ?", bangumiID).
		Update("tmdb_id", nil).Error
}

// ============ BangumiParse 关联方法 ============

// CreateBangumiParse 创建番剧解析器
func (db *DB) CreateBangumiParse(ctx context.Context, parser *model.EpisodeMetadata) error {
	return db.gorm.WithContext(ctx).Save(parser).Error
}

// GetBangumiParseByID 根据 ID 获取番剧解析器
func (db *DB) GetBangumiParseByID(ctx context.Context, id uint) (*model.EpisodeMetadata, error) {
	var parser model.EpisodeMetadata
	err := db.gorm.WithContext(ctx).First(&parser, id).Error
	if err != nil {
		return nil, err
	}
	return &parser, nil
}

// GetBangumisByParseID 根据 ParseID 查找关联的 Bangumi（一对多：EpisodeMetadata.BangumiID）
func (db *DB) GetBangumisByParseID(ctx context.Context, parserID uint) ([]*model.Bangumi, error) {
	var parser model.EpisodeMetadata
	if err := db.gorm.WithContext(ctx).First(&parser, parserID).Error; err != nil {
		return nil, err
	}
	var bangumi model.Bangumi
	if err := db.gorm.WithContext(ctx).First(&bangumi, parser.BangumiID).Error; err != nil {
		return nil, err
	}
	return []*model.Bangumi{&bangumi}, nil
}

// GetParsesByBangumiID 根据 BangumiID 查找所有关联的 Parse（一对多：EpisodeMetadata.BangumiID）
func (db *DB) GetParsesByBangumiID(ctx context.Context, bangumiID uint) ([]*model.EpisodeMetadata, error) {
	var parsers []*model.EpisodeMetadata
	err := db.gorm.WithContext(ctx).Where("bangumi_id = ?", bangumiID).Find(&parsers).Error
	return parsers, err
}

// ============ Bangumi 和 BangumiParse 关联方法 ============

// AddParsesToBangumi 为 Bangumi 添加多个 Parse（一对多关系）
func (db *DB) AddParsesToBangumi(ctx context.Context, bangumiID uint, parsers []*model.EpisodeMetadata) error {
	var bangumi model.Bangumi
	if err := db.gorm.WithContext(ctx).First(&bangumi, bangumiID).Error; err != nil {
		return err
	}
	return db.gorm.WithContext(ctx).Model(&bangumi).Association("EpisodeMetadata").Append(parsers)
}

// ReplaceParsesToBangumi 替换 Bangumi 的所有 Parse（一对多关系）
func (db *DB) ReplaceParsesToBangumi(ctx context.Context, bangumiID uint, parsers []*model.EpisodeMetadata) error {
	var bangumi model.Bangumi
	if err := db.gorm.WithContext(ctx).First(&bangumi, bangumiID).Error; err != nil {
		return err
	}
	return db.gorm.WithContext(ctx).Model(&bangumi).Association("EpisodeMetadata").Replace(parsers)
}

// RemoveParsesFromBangumi 从 Bangumi 中移除指定的 Parse（一对多关系）
func (db *DB) RemoveParsesFromBangumi(ctx context.Context, bangumiID uint, parsers []*model.EpisodeMetadata) error {
	var bangumi model.Bangumi
	if err := db.gorm.WithContext(ctx).First(&bangumi, bangumiID).Error; err != nil {
		return err
	}
	return db.gorm.WithContext(ctx).Model(&bangumi).Association("EpisodeMetadata").Delete(parsers)
}

// ClearParsesFromBangumi 清空 Bangumi 的所有 Parse（一对多关系）
func (db *DB) ClearParsesFromBangumi(ctx context.Context, bangumiID uint) error {
	var bangumi model.Bangumi
	if err := db.gorm.WithContext(ctx).First(&bangumi, bangumiID).Error; err != nil {
		return err
	}
	return db.gorm.WithContext(ctx).Model(&bangumi).Association("EpisodeMetadata").Clear()
}

// CountParsesOfBangumi 统计 Bangumi 关联的 Parse 数量
func (db *DB) CountParsesOfBangumi(ctx context.Context, bangumiID uint) (int64, error) {
	var bangumi model.Bangumi
	if err := db.gorm.WithContext(ctx).First(&bangumi, bangumiID).Error; err != nil {
		return 0, err
	}
	return db.gorm.WithContext(ctx).Model(&bangumi).Association("EpisodeMetadata").Count(), nil
}

// AddBangumiToParse 将多个 EpisodeMetadata 关联到指定 Bangumi（更新 BangumiID 外键）
func (db *DB) AddBangumiToParse(ctx context.Context, bangumiID uint, parsers []*model.EpisodeMetadata) error {
	return db.gorm.WithContext(ctx).Model(&model.EpisodeMetadata{}).
		Where("id IN ?", parseIDs(parsers)).
		Update("bangumi_id", bangumiID).Error
}

func parseIDs(parsers []*model.EpisodeMetadata) []uint {
	ids := make([]uint, len(parsers))
	for i, p := range parsers {
		ids[i] = p.ID
	}
	return ids
}
