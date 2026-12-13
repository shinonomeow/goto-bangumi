package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"goto-bangumi/internal/apperrors"
	"goto-bangumi/internal/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// AnimeDB 封装 animes、anime_sources 与 title_mappings 三张表的聚合持久化与跨源归并操作。
type AnimeDB struct {
	gorm *gorm.DB
}

func preloadAnimeDetails(tx *gorm.DB) *gorm.DB {
	return tx.
		Preload("Sources").
		Preload("Subscriptions", func(db *gorm.DB) *gorm.DB {
			return db.Preload("RSSFeed").Order("id ASC")
		}).
		Preload("TitleMappings", func(db *gorm.DB) *gorm.DB {
			return db.Order("id ASC")
		})
}

// CreateOrMerge 按“Mikan / BgmTV 优先，TMDB 冲突保护”的规则在单事务内查找或创建番剧季，
// 并幂等合并外部数据源快照（Sources）、标题识别缓存（TitleMappings）、追番规则（Subscriptions）与预置单集（Episodes）。
func (a *AnimeDB) CreateOrMerge(ctx context.Context, candidate *model.Anime) (*model.Anime, error) {
	if candidate == nil {
		return nil, errors.New("anime candidate is nil")
	}
	if candidate.Season <= 0 {
		candidate.Season = 1
	}

	var resultID uint
	err := a.gorm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		matched, err := findMatchingAnimeTx(tx, candidate)
		if err != nil {
			return err
		}

		if matched != nil {
			slog.Debug("[database] 命中已有番剧季，执行跨源归并",
				"id", matched.ID, "title", matched.EffectiveTitle(), "season", matched.Season)
			if err := mergeIntoExistingAnimeTx(tx, matched, candidate); err != nil {
				return err
			}
			resultID = matched.ID
			return nil
		}

		if err := createNewAnimeTx(tx, candidate); err != nil {
			return err
		}
		slog.Info("[database] 创建新番剧季档案",
			"id", candidate.ID, "title", candidate.EffectiveTitle(), "year", candidate.Year, "season", candidate.Season)
		resultID = candidate.ID
		return nil
	})
	if err != nil {
		return nil, err
	}

	resolved, err := a.GetByID(ctx, resultID)
	if err != nil {
		return nil, err
	}
	*candidate = *resolved
	return resolved, nil
}

// Create 创建或归并番剧季（回写合成后的主键与关联详情到 anime）。
func (a *AnimeDB) Create(ctx context.Context, anime *model.Anime) error {
	_, err := a.CreateOrMerge(ctx, anime)
	return err
}

// findMatchingAnimeTx 在事务内按权威优先级匹配已有 Anime：
//  1. 先查按季独立编号的精确源（Mikan -> BgmTV）；
//  2. 未命中时再查 TMDB (external_id, season)，但若候选 Anime 已绑定了不同的 Mikan / BgmTV ID，
//     视为分割放送下半季冲突，拒绝合并以避免冲掉上半季集数；
//  3. 无任何外部数据源时（如纯本地兜底或手工录入），按 (有效标题, 季度) 查重。
func findMatchingAnimeTx(tx *gorm.DB, candidate *model.Anime) (*model.Anime, error) {
	inMikan := candidate.SourceByProvider(model.ProviderMikan)
	inBgm := candidate.SourceByProvider(model.ProviderBgmTV)
	inTMDB := candidate.SourceByProvider(model.ProviderTMDB)

	// 1. Mikan / BgmTV 精确季源优先
	for _, exact := range []*model.AnimeSource{inMikan, inBgm} {
		if exact == nil || strings.TrimSpace(exact.ExternalID) == "" {
			continue
		}
		var src model.AnimeSource
		err := tx.Where("provider = ? AND external_id = ?", exact.Provider, exact.ExternalID).
			Order("anime_id ASC").
			First(&src).Error
		if err == nil {
			var found model.Anime
			if err := preloadAnimeDetails(tx).First(&found, src.AnimeID).Error; err != nil {
				return nil, err
			}
			return &found, nil
		}
		if !errors.Is(err, apperrors.ErrNotFound) {
			return nil, err
		}
	}

	// 2. TMDB (external_id, season) 匹配（附带分割季冲突保护）
	if inTMDB != nil && strings.TrimSpace(inTMDB.ExternalID) != "" {
		tmdbSeason := inTMDB.Season
		if tmdbSeason <= 0 {
			tmdbSeason = candidate.Season
		}
		var tmdbSources []model.AnimeSource
		if err := tx.Where("provider = ? AND external_id = ? AND season = ?",
			model.ProviderTMDB, inTMDB.ExternalID, tmdbSeason).
			Order("anime_id ASC").
			Find(&tmdbSources).Error; err != nil {
			return nil, err
		}
		for _, src := range tmdbSources {
			var cand model.Anime
			if err := preloadAnimeDetails(tx).First(&cand, src.AnimeID).Error; err != nil {
				if errors.Is(err, apperrors.ErrNotFound) {
					continue
				}
				return nil, err
			}
			if hasExactSourceConflict(&cand, inMikan, inBgm) {
				continue
			}
			return &cand, nil
		}
	}

	// 3. 无任何外部数据源时，按 (标题, 季度) 幂等查重
	if len(candidate.Sources) == 0 {
		title := candidate.EffectiveTitle()
		if title != "" {
			var found model.Anime
			err := preloadAnimeDetails(tx).
				Where("(title = ? OR custom_title = ?) AND season = ?", title, title, candidate.Season).
				Order("id ASC").
				First(&found).Error
			if err == nil {
				return &found, nil
			}
			if !errors.Is(err, apperrors.ErrNotFound) {
				return nil, err
			}
		}
	}

	return nil, nil
}

// hasExactSourceConflict 判断候选 Anime 已有的 Mikan / BgmTV ID 是否与新解析到的 ID 发生明确冲突。
func hasExactSourceConflict(existing *model.Anime, inMikan, inBgm *model.AnimeSource) bool {
	if inMikan != nil && inMikan.ExternalID != "" {
		if oldMikan := existing.SourceByProvider(model.ProviderMikan); oldMikan != nil &&
			oldMikan.ExternalID != "" && oldMikan.ExternalID != inMikan.ExternalID {
			return true
		}
	}
	if inBgm != nil && inBgm.ExternalID != "" {
		if oldBgm := existing.SourceByProvider(model.ProviderBgmTV); oldBgm != nil &&
			oldBgm.ExternalID != "" && oldBgm.ExternalID != inBgm.ExternalID {
			return true
		}
	}
	return false
}

func createNewAnimeTx(tx *gorm.DB, candidate *model.Anime) error {
	sources := append([]model.AnimeSource(nil), candidate.Sources...)
	mappings := append([]model.TitleMapping(nil), candidate.TitleMappings...)
	subs := append([]model.Subscription(nil), candidate.Subscriptions...)

	if len(sources) > 0 {
		candidate.ApplySources(sources, candidate.Title, candidate.Season, candidate.Year)
	}
	if candidate.Weekday < model.WeekdayUnknown || candidate.Weekday > 6 {
		if w := model.ParseWeekday(candidate.AirDate); w != model.WeekdayUnknown {
			candidate.Weekday = w
		} else {
			candidate.Weekday = model.WeekdayUnknown
		}
	}

	if err := tx.Omit(clause.Associations).Create(candidate).Error; err != nil {
		return fmt.Errorf("insert anime: %w", err)
	}

	if err := upsertSourcesTx(tx, candidate.ID, sources); err != nil {
		return err
	}
	if err := upsertTitleMappingsTx(tx, candidate.ID, mappings); err != nil {
		return err
	}
	if err := upsertSubscriptionsTx(tx, candidate.ID, subs); err != nil {
		return err
	}
	return ensureEpisodesTx(tx, candidate.ID, candidate.TotalEpisodes)
}

func mergeIntoExistingAnimeTx(tx *gorm.DB, existing *model.Anime, incoming *model.Anime) error {
	if err := upsertSourcesTx(tx, existing.ID, incoming.Sources); err != nil {
		return err
	}

	var allSources []model.AnimeSource
	if err := tx.Where("anime_id = ?", existing.ID).Find(&allSources).Error; err != nil {
		return err
	}
	if len(allSources) > 0 {
		existing.ApplySources(allSources, incoming.Title, incoming.Season, incoming.Year)
	} else {
		if existing.PosterURL == "" && incoming.PosterURL != "" {
			existing.PosterURL = incoming.PosterURL
		}
		if existing.Year == "" && incoming.Year != "" {
			existing.Year = incoming.Year
		}
	}

	if err := tx.Omit(clause.Associations).Save(existing).Error; err != nil {
		return fmt.Errorf("update merged anime %d: %w", existing.ID, err)
	}
	if err := upsertTitleMappingsTx(tx, existing.ID, incoming.TitleMappings); err != nil {
		return err
	}
	if err := upsertSubscriptionsTx(tx, existing.ID, incoming.Subscriptions); err != nil {
		return err
	}
	return ensureEpisodesTx(tx, existing.ID, existing.TotalEpisodes)
}

func upsertSourcesTx(tx *gorm.DB, animeID uint, sources []model.AnimeSource) error {
	now := time.Now()
	for i := range sources {
		src := sources[i]
		if src.Provider == "" || src.ExternalID == "" {
			continue
		}
		src.ID = 0
		src.AnimeID = animeID
		if src.SyncedAt.IsZero() {
			src.SyncedAt = now
		}
		err := tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "anime_id"}, {Name: "provider"}},
			DoUpdates: clause.AssignmentColumns([]string{
				"external_id", "season", "title", "original_title",
				"poster_url", "year", "episode_count", "air_date",
				"broadcast_status", "vote_average", "synced_at",
			}),
		}).Create(&src).Error
		if err != nil {
			return fmt.Errorf("upsert anime_source (%s=%s): %w", src.Provider, src.ExternalID, err)
		}
	}
	return nil
}

func upsertTitleMappingsTx(tx *gorm.DB, animeID uint, mappings []model.TitleMapping) error {
	for i := range mappings {
		m := mappings[i]
		m.NormTitle = strings.TrimSpace(m.NormTitle)
		if m.NormTitle == "" {
			continue
		}
		if m.Season <= 0 {
			m.Season = 1
		}
		m.ID = 0
		m.AnimeID = animeID
		err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "norm_title"}, {Name: "season"}, {Name: "subgroup"}},
			DoNothing: true,
		}).Create(&m).Error
		if err != nil {
			return fmt.Errorf("upsert title_mapping (%q, S%d, %q): %w", m.NormTitle, m.Season, m.Subgroup, err)
		}
	}
	return nil
}

func upsertSubscriptionsTx(tx *gorm.DB, animeID uint, subs []model.Subscription) error {
	for i := range subs {
		s := subs[i]
		s.ID = 0
		s.AnimeID = animeID
		err := tx.Omit(clause.Associations).Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "anime_id"}, {Name: "subgroup"}},
			DoNothing: true,
		}).Create(&s).Error
		if err != nil {
			return fmt.Errorf("upsert subscription (anime=%d, group=%q): %w", animeID, s.Subgroup, err)
		}
	}
	return nil
}

func ensureEpisodesTx(tx *gorm.DB, animeID uint, total int) error {
	if animeID == 0 || total <= 0 {
		return nil
	}
	episodes := make([]model.Episode, 0, total)
	for ep := 1; ep <= total; ep++ {
		episodes = append(episodes, model.Episode{
			AnimeID:   animeID,
			IsSpecial: false,
			Number:    ep,
			Version:   1,
		})
	}
	return tx.Omit(clause.Associations).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "anime_id"}, {Name: "is_special"}, {Name: "number"}},
		DoNothing: true,
	}).Create(&episodes).Error
}

// ResolveBySource 按外部数据源标识精确查找关联的 Anime。
// 对于 Mikan / BgmTV 等天生按季拆分的源忽略 season；对于 TMDB 同时匹配 season。
func (a *AnimeDB) ResolveBySource(ctx context.Context, provider, externalID string, season int) (*model.Anime, error) {
	provider = strings.TrimSpace(provider)
	externalID = strings.TrimSpace(externalID)
	if provider == "" || externalID == "" {
		return nil, apperrors.New(apperrors.ErrNotFound, "empty external source key")
	}

	q := a.gorm.WithContext(ctx).Where("provider = ? AND external_id = ?", provider, externalID)
	if provider == model.ProviderTMDB && season > 0 {
		q = q.Where("season = ?", season)
	}

	var src model.AnimeSource
	if err := q.Order("anime_id ASC").First(&src).Error; err != nil {
		return nil, err
	}
	return a.GetByID(ctx, src.AnimeID)
}

// ResolveByTitleMapping 根据内存解析出的标准化标题、季号与字幕组查找对应的 Anime：
//  1. 优先精确命中 UNIQUE(norm_title, season, subgroup)；
//  2. 若未命中（例如聚合源出现同一番剧的新字幕组），检查同 (norm_title, season) 是否已唯一指向某个 Anime，
//     若是则直接复用该 Anime，省去重复请求外部元数据 API。
func (a *AnimeDB) ResolveByTitleMapping(ctx context.Context, normTitle string, season int, subgroup string) (*model.Anime, error) {
	normTitle = strings.TrimSpace(normTitle)
	if normTitle == "" {
		return nil, apperrors.New(apperrors.ErrNotFound, "empty normalized title")
	}
	if season <= 0 {
		season = 1
	}

	var exact model.TitleMapping
	err := a.gorm.WithContext(ctx).
		Where("norm_title = ? AND season = ? AND subgroup = ?", normTitle, season, subgroup).
		First(&exact).Error
	if err == nil {
		return a.GetByID(ctx, exact.AnimeID)
	}
	if !errors.Is(err, apperrors.ErrNotFound) {
		return nil, err
	}

	var animeIDs []uint
	if err := a.gorm.WithContext(ctx).Model(&model.TitleMapping{}).
		Where("norm_title = ? AND season = ?", normTitle, season).
		Distinct("anime_id").
		Pluck("anime_id", &animeIDs).Error; err != nil {
		return nil, err
	}
	if len(animeIDs) == 1 {
		return a.GetByID(ctx, animeIDs[0])
	}
	return nil, apperrors.New(apperrors.ErrNotFound, fmt.Sprintf("title mapping not found for %q S%d", normTitle, season))
}

// UpsertTitleMapping 幂等注册一条标题识别路由映射（已存在相同唯一键时跳过）。
func (a *AnimeDB) UpsertTitleMapping(ctx context.Context, mapping *model.TitleMapping) error {
	if mapping == nil {
		return nil
	}
	return upsertTitleMappingsTx(a.gorm.WithContext(ctx), mapping.AnimeID, []model.TitleMapping{*mapping})
}

// Update 更新 Anime 主表自身字段（不级联覆盖子表集合）。
func (a *AnimeDB) Update(ctx context.Context, anime *model.Anime) error {
	return a.gorm.WithContext(ctx).Omit(clause.Associations).Save(anime).Error
}

// GetByID 根据主键 ID 获取 Anime 及其外部源、订阅规则与标题映射详情。
func (a *AnimeDB) GetByID(ctx context.Context, id uint) (*model.Anime, error) {
	var anime model.Anime
	if err := preloadAnimeDetails(a.gorm.WithContext(ctx)).First(&anime, id).Error; err != nil {
		return nil, err
	}
	return &anime, nil
}

// GetByTitle 根据有效标题（和可选季号）查找 Anime（供重命名器从下载目录反查番剧档案使用）。
func (a *AnimeDB) GetByTitle(ctx context.Context, title string, season int) (*model.Anime, error) {
	title = strings.TrimSpace(title)
	q := preloadAnimeDetails(a.gorm.WithContext(ctx)).
		Where("custom_title = ? OR title = ?", title, title)
	if season > 0 {
		q = q.Where("season = ?", season)
	}
	var anime model.Anime
	if err := q.Order("id ASC").First(&anime).Error; err != nil {
		return nil, err
	}
	return &anime, nil
}

// List 获取全部番剧季及其关联详情（包含已禁用记录，按 ID 升序排列）。
func (a *AnimeDB) List(ctx context.Context) ([]*model.Anime, error) {
	var list []*model.Anime
	err := preloadAnimeDetails(a.gorm.WithContext(ctx)).Order("id ASC").Find(&list).Error
	return list, err
}

// ListActive 获取全部处于启用状态的番剧季及其关联详情。
func (a *AnimeDB) ListActive(ctx context.Context) ([]*model.Anime, error) {
	var list []*model.Anime
	err := preloadAnimeDetails(a.gorm.WithContext(ctx)).
		Where("enabled = ?", true).
		Order("id ASC").
		Find(&list).Error
	return list, err
}

// SetEnabled 设置一个或多个番剧季的总启用状态（整番禁用后聚合刷新命中会直接静默跳过）。
func (a *AnimeDB) SetEnabled(ctx context.Context, enabled bool, ids ...uint) error {
	if len(ids) == 0 {
		return nil
	}
	res := a.gorm.WithContext(ctx).Model(&model.Anime{}).
		Where("id IN ?", ids).
		Update("enabled", enabled)
	if res.Error != nil {
		return res.Error
	}
	if len(ids) == 1 && res.RowsAffected == 0 {
		return apperrors.New(apperrors.ErrNotFound, fmt.Sprintf("anime %d not found", ids[0]))
	}
	return nil
}

// Delete 物理删除指定 ID 的番剧季（依靠 SQLite 外键级联清理关联的 sources / subscriptions / mappings / episodes，并将 torrents.anime_id 置 NULL）。
func (a *AnimeDB) Delete(ctx context.Context, ids ...uint) error {
	if len(ids) == 0 {
		return nil
	}
	return a.gorm.WithContext(ctx).Delete(&model.Anime{}, ids).Error
}

// ResetAll 清空所有番剧季及其级联规则、外部源、标题映射与单集进度。
func (a *AnimeDB) ResetAll(ctx context.Context) error {
	return a.gorm.WithContext(ctx).
		Session(&gorm.Session{AllowGlobalUpdate: true}).
		Delete(&model.Anime{}).Error
}
