package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// RawLog 是配置文件里的一条日志登记：path 逐个登记，glob 按通配符自动发现。
// Multiline 为空表示沿用全局开关，非空时单条覆盖全局（path 项与 glob 项都支持）。
type RawLog struct {
	Name      string `yaml:"name"`
	Path      string `yaml:"path"`
	Glob      string `yaml:"glob"`
	Multiline *bool  `yaml:"multiline"`
}

// Config 是 zlog 的配置。
type Config struct {
	Logs           []RawLog `yaml:"logs"`
	TimeFormat     string   `yaml:"time_format"`
	MaxBufferLines int      `yaml:"max_buffer_lines"`
	ReadChunkKB    int      `yaml:"read_chunk_kb"`
	// Multiline 是多行日志（堆栈聚合）全局开关，默认关闭，缺省不改变现有行为。
	Multiline bool `yaml:"multiline"`
}

// Entry 是一个可查看的日志项。Group 是它所属配置项的目录，用于列表页分组显示。
// Multiline 是该日志的最终取值：全局开关被单条配置覆盖后的结果。
type Entry struct {
	Name      string
	Path      string
	Group     string
	Size      int64
	Mod       time.Time
	Exists    bool
	Multiline bool
}

const (
	defaultMaxLines = 5000
	defaultChunkKB  = 256
)

func normalizeConfig(c *Config) {
	if c.MaxBufferLines <= 0 {
		c.MaxBufferLines = defaultMaxLines
	}
	if c.ReadChunkKB <= 0 {
		c.ReadChunkKB = defaultChunkKB
	}
	if c.ReadChunkKB > 4096 {
		c.ReadChunkKB = 4096
	}
}

func validateConfig(c *Config) error {
	for i, r := range c.Logs {
		p := strings.TrimSpace(r.Path)
		g := strings.TrimSpace(r.Glob)
		if p == "" && g == "" {
			return fmt.Errorf("配置 logs[%d] 缺少 path 或 glob", i)
		}
		if p != "" && !filepath.IsAbs(p) {
			return fmt.Errorf("配置 logs[%d].path 必须是绝对路径：%s", i, p)
		}
		if g != "" && !filepath.IsAbs(g) {
			return fmt.Errorf("配置 logs[%d].glob 必须是绝对路径：%s", i, g)
		}
	}
	return nil
}

// loadConfig 按优先级找配置：-c 显式路径 > ~/.config/zlog/config.yaml > /etc/zlog/config.yaml。
// 都找不到时返回空配置（仍可用路径参数直接看文件）。
func loadConfig(explicit string) (*Config, string, error) {
	var cands []string
	if explicit != "" {
		cands = append(cands, explicit)
	} else {
		if home, err := os.UserHomeDir(); err == nil {
			cands = append(cands, filepath.Join(home, ".config", "zlog", "config.yaml"))
		}
		cands = append(cands, "/etc/zlog/config.yaml")
	}
	for _, p := range cands {
		data, err := os.ReadFile(p)
		if err != nil {
			if explicit != "" {
				return nil, "", fmt.Errorf("读取配置失败：%w", err)
			}
			continue
		}
		var c Config
		if err := yaml.Unmarshal(data, &c); err != nil {
			return nil, "", fmt.Errorf("解析配置 %s 失败：%w", p, err)
		}
		if err := validateConfig(&c); err != nil {
			return nil, "", fmt.Errorf("%s：%w", p, err)
		}
		normalizeConfig(&c)
		return &c, p, nil
	}
	c := &Config{}
	normalizeConfig(c)
	return c, "", nil
}

// expandEntries 把配置展开成日志清单：path 项按登记顺序，glob 项按路径排序展开。
// 每条日志的多行开关取「全局 multiline」被「单条 multiline」覆盖后的最终值。
func expandEntries(cfg *Config) []Entry {
	var out []Entry
	seen := map[string]bool{}
	add := func(group, name, path string, multiline bool) {
		abs := filepath.Clean(path)
		if !filepath.IsAbs(abs) || seen[abs] {
			return
		}
		seen[abs] = true
		if name == "" {
			name = filepath.Base(abs)
		}
		out = append(out, Entry{Name: name, Path: abs, Group: group, Multiline: multiline})
	}
	for _, r := range cfg.Logs {
		// 单条配置优先；没写就沿用全局开关
		multiline := cfg.Multiline
		if r.Multiline != nil {
			multiline = *r.Multiline
		}
		if p := strings.TrimSpace(r.Path); p != "" {
			add(filepath.Dir(filepath.Clean(p)), strings.TrimSpace(r.Name), p, multiline)
		}
		if g := strings.TrimSpace(r.Glob); g != "" {
			group := filepath.Dir(filepath.Clean(g))
			matches, _ := filepath.Glob(g)
			sort.Strings(matches)
			for _, mp := range matches {
				if fi, err := os.Stat(mp); err == nil && !fi.IsDir() {
					add(group, "", mp, multiline)
				}
			}
		}
	}
	return out
}
