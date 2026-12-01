package network

import (
	"bytes"
	"sync"
	"time"
)

type cacheEntry struct {
	data      []byte
	createdAt time.Time
	expiresAt time.Time
}

// MemoryCache 线程安全的轻量内存缓存，支持单条目 TTL 与容量淘汰。
type MemoryCache struct {
	mu         sync.RWMutex
	entries    map[string]cacheEntry
	maxSize    int
	defaultTTL time.Duration
}

// NewMemoryCache 创建内存缓存实例。
func NewMemoryCache(maxSize int, defaultTTL time.Duration) *MemoryCache {
	if maxSize <= 0 {
		maxSize = DefaultMaxCacheSize
	}
	if defaultTTL <= 0 {
		defaultTTL = DefaultCacheTTL
	}
	return &MemoryCache{
		entries:    make(map[string]cacheEntry),
		maxSize:    maxSize,
		defaultTTL: defaultTTL,
	}
}

// Get 读取未过期的缓存副本；已过期条目会被惰性删除。
func (c *MemoryCache) Get(key string) ([]byte, bool) {
	now := time.Now()

	c.mu.RLock()
	entry, ok := c.entries[key]
	if !ok {
		c.mu.RUnlock()
		return nil, false
	}
	if !now.After(entry.expiresAt) {
		data := bytes.Clone(entry.data)
		c.mu.RUnlock()
		return data, true
	}
	c.mu.RUnlock()

	c.mu.Lock()
	if cur, exists := c.entries[key]; exists && now.After(cur.expiresAt) {
		delete(c.entries, key)
	}
	c.mu.Unlock()
	return nil, false
}

// Set 写入缓存条目；ttl <= 0 时使用默认 TTL。
func (c *MemoryCache) Set(key string, value []byte, ttl time.Duration) {
	if ttl <= 0 {
		ttl = c.defaultTTL
	}
	now := time.Now()

	c.mu.Lock()
	defer c.mu.Unlock()

	if _, exists := c.entries[key]; !exists && len(c.entries) >= c.maxSize {
		c.evictLocked(now)
	}

	c.entries[key] = cacheEntry{
		data:      bytes.Clone(value),
		createdAt: now,
		expiresAt: now.Add(ttl),
	}
}

// Delete 删除指定缓存条目。
func (c *MemoryCache) Delete(key string) {
	c.mu.Lock()
	delete(c.entries, key)
	c.mu.Unlock()
}

// Clear 清空全部缓存。
func (c *MemoryCache) Clear() {
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
}

// evictLocked 先清理全部已过期条目；若仍满则淘汰最早写入的一条。
func (c *MemoryCache) evictLocked(now time.Time) {
	for k, e := range c.entries {
		if now.After(e.expiresAt) {
			delete(c.entries, k)
		}
	}
	if len(c.entries) < c.maxSize {
		return
	}

	var oldestKey string
	var oldestAt time.Time
	first := true
	for k, e := range c.entries {
		if first || e.createdAt.Before(oldestAt) {
			oldestKey = k
			oldestAt = e.createdAt
			first = false
		}
	}
	if oldestKey != "" {
		delete(c.entries, oldestKey)
	}
}
