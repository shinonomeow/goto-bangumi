// Package database 提供基于 SQLite + GORM 的数据库连接与各领域持久化操作。
package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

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
	gorm         *gorm.DB
	RSS          *RSSDB
	Anime        *AnimeDB
	Subscription *SubscriptionDB
	Torrent      *TorrentDB
	Episode      *EpisodeDB
}

func newDB(gormDB *gorm.DB) *DB {
	return &DB{
		gorm:         gormDB,
		RSS:          &RSSDB{gorm: gormDB},
		Anime:        &AnimeDB{gorm: gormDB},
		Subscription: &SubscriptionDB{gorm: gormDB},
		Torrent:      &TorrentDB{gorm: gormDB},
		Episode:      &EpisodeDB{gorm: gormDB},
	}
}

// buildSQLiteDSN 构造附带连接级 PRAGMA 参数的 SQLite DSN，确保连接池创建的每个连接均开启外键约束与并发保护。
func buildSQLiteDSN(rawPath string) (dsn string, isMemory bool) {
	trimmed := strings.TrimSpace(rawPath)
	isMemory = trimmed == ":memory:" || strings.Contains(trimmed, "mode=memory")

	var pragmas []string
	if isMemory {
		pragmas = []string{
			"_pragma=foreign_keys(1)",
			"_pragma=busy_timeout(5000)",
		}
	} else {
		pragmas = []string{
			"_pragma=foreign_keys(1)",
			"_pragma=journal_mode(WAL)",
			"_pragma=busy_timeout(5000)",
			"_pragma=synchronous(NORMAL)",
		}
	}

	sep := "?"
	if strings.Contains(trimmed, "?") {
		sep = "&"
	}
	return trimmed + sep + strings.Join(pragmas, "&"), isMemory
}

// NewDB 创建数据库连接并自动迁移 7 张核心业务表。
// dsn 为 nil 时使用默认路径 ./data/data.db，传入 ":memory:" 可创建内存数据库。
func NewDB(dsn *string) (*DB, error) {
	rawPath := filepath.Join("./data/data.db")
	if dsn != nil {
		rawPath = *dsn
	}
	fullDSN, isMemory := buildSQLiteDSN(rawPath)

	gormDB, err := gorm.Open(sqlite.Open(fullDSN), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil, err
	}
	if sqlDB, err := gormDB.DB(); err == nil && isMemory {
		// SQLite 内存库按连接隔离，必须限制单连接以避免多协程访问到空白内存库
		sqlDB.SetMaxOpenConns(1)
	}
	if err := registerErrorCallbacks(gormDB); err != nil {
		return nil, fmt.Errorf("register gorm callbacks: %w", err)
	}

	slog.Info("数据库连接成功", slog.String("path", rawPath))

	// 按外键拓扑顺序迁移 7 张核心数据表
	if err := gormDB.AutoMigrate(
		&model.RSSFeed{},
		&model.Anime{},
		&model.AnimeSource{},
		&model.Subscription{},
		&model.TitleMapping{},
		&model.Torrent{},
		&model.Episode{},
	); err != nil {
		return nil, fmt.Errorf("migrate database: %w", err)
	}

	return newDB(gormDB), nil
}

// Close 关闭数据库连接。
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
