// Package conf provides configuration loading and persistence.
package conf

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/BurntSushi/toml"
	"github.com/ilyakaznacheev/cleanenv"

	"goto-bangumi/internal/model"
)

var (
	mu         sync.RWMutex
	cfg        *model.Config
	configDir  = "./config"
	configFile = "config.toml"
	configPath = filepath.Join(configDir, configFile)
)

// Init loads config from TOML file, fills defaults from env-default tags
// and environment variables, then writes the complete config back to TOML.
func Init() error {
	mu.Lock()
	defer mu.Unlock()

	loaded := &model.Config{}
	if err := cleanenv.ReadConfig(configPath, loaded); err != nil {
		// 判断是否是文件不存在错误，如果是则创建一个空的配置文件
		if !os.IsNotExist(err) {
			return err
		}
		// Ensure config directory exists
		if err := os.MkdirAll(configDir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(configPath, nil, 0o644); err != nil {
			return err
		}
		slog.Info("[conf] 配置文件创建成功", "path", configPath)
		if err := cleanenv.ReadConfig(configPath, loaded); err != nil {
			slog.Warn("[conf] 配置文件读取失败", "error", err)
			return err
		}
	}

	// Write complete config back (backfill defaults)
	cfg = loaded
	return save(cfg)
}

// Get returns a snapshot copy of the global config.
func Get() *model.Config {
	mu.RLock()
	defer mu.RUnlock()

	if cfg == nil {
		return nil
	}
	cp := *cfg
	cp.Parser.Filter = slices.Clone(cfg.Parser.Filter)
	cp.Parser.Include = slices.Clone(cfg.Parser.Include)
	return &cp
}

// Update applies a mutation to the config and persists it.
func Update(fn func(*model.Config)) error {
	mu.Lock()
	defer mu.Unlock()

	if cfg == nil {
		cfg = &model.Config{}
	}
	fn(cfg)
	return save(cfg)
}

// save marshals the config to TOML and writes it to the config file.
func save(c *model.Config) error {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(c); err != nil {
		return err
	}
	if err := os.WriteFile(configPath, buf.Bytes(), 0o644); err != nil {
		return err
	}
	slog.Info("[conf] 配置文件已更新", "path", configPath)
	return nil
}
