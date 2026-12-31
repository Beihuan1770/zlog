package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// version 是版本号唯一来源（发布时更新此处）。
var version = "v0.1.0"

// options 是命令行参数：选项可出现在名称前后任意位置。
type options struct {
	cfgPath string
	version bool
	help    bool
	once    bool
	lines   int
	grep    string
	at      string
	target  string
}

func usage() {
	fmt.Printf(`zlog %s · 中文终端日志查看工具

用法：
  zlog [选项] [日志名称或路径]        启动界面（不给名称则进入日志列表）
  zlog --once [选项] 名称            输出纯文本快照（测试/脚本用）

选项：
  -c, --config <路径>   配置文件路径（默认 ~/.config/zlog/config.yaml 或 /etc/zlog/config.yaml）
      --once            输出一段纯文本后退出（无需交互终端）
      --lines <N>       配合 --once：输出行数（默认 24）
      --grep <表达式>   配合 --once：关键词表达式，如 "error and timeout not debug"
      --at <时间>       配合 --once：从这个时间点开始，如 14:00 或 "2026-12-31 14:00:00"
      --version         显示版本号
  -h, --help            显示帮助
`, version)
}

func parseArgs(args []string) (*options, error) {
	o := &options{lines: 24}
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-" || !strings.HasPrefix(a, "-") {
			pos = append(pos, a)
			continue
		}
		name, inline, hasInline := a, "", false
		if k := strings.IndexByte(a, '='); k >= 0 {
			name, inline, hasInline = a[:k], a[k+1:], true
		}
		name = strings.TrimLeft(name, "-")
		val := func() (string, error) {
			if hasInline {
				return inline, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("选项 %s 缺少参数", a)
			}
			i++
			return args[i], nil
		}
		switch name {
		case "c", "config":
			v, err := val()
			if err != nil {
				return nil, err
			}
			o.cfgPath = v
		case "once":
			o.once = true
		case "lines":
			v, err := val()
			if err != nil {
				return nil, err
			}
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("--lines 需要正整数：%s", v)
			}
			o.lines = n
		case "grep":
			v, err := val()
			if err != nil {
				return nil, err
			}
			o.grep = v
		case "at":
			v, err := val()
			if err != nil {
				return nil, err
			}
			o.at = v
		case "version", "v":
			o.version = true
		case "help", "h":
			o.help = true
		default:
			return nil, fmt.Errorf("未知选项：%s", a)
		}
	}
	o.target = strings.TrimSpace(strings.Join(pos, " "))
	return o, nil
}

func main() {
	opts, err := parseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "参数错误：", err)
		usage()
		os.Exit(2)
	}
	if opts.help {
		usage()
		return
	}
	if opts.version {
		fmt.Println("zlog " + version)
		return
	}

	cfg, _, err := loadConfig(opts.cfgPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "配置错误：", err)
		os.Exit(1)
	}
	entries := expandEntries(cfg)
	target := opts.target

	if opts.once {
		entry, err := resolveEntry(entries, target, true)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		printOnce(cfg, *entry, opts.lines, opts.grep, opts.at)
		return
	}

	if !isTTY() {
		fmt.Fprintln(os.Stderr, "当前不是交互终端，无法启动界面。可改用：zlog --once [-c 配置] 名称")
		os.Exit(1)
	}

	var entry *Entry
	if target != "" {
		e, err := resolveEntry(entries, target, true)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		entry = e
	}
	m := NewModel(cfg, entries)
	if entry != nil {
		m.openEntry(entry)
	}
	if err := runTUI(m); err != nil {
		fmt.Fprintln(os.Stderr, "启动失败：", err)
		os.Exit(1)
	}
}

func isTTY() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// resolveEntry 按 名称完全匹配 > 路径完全匹配 > 名称/路径子串匹配 > 临时路径 的顺序解析目标日志。
func resolveEntry(entries []Entry, target string, must bool) (*Entry, error) {
	if target == "" {
		if must {
			return nil, fmt.Errorf("请指定日志名称或路径（可用：%s）", entryNames(entries, nil))
		}
		return nil, nil
	}
	for i := range entries {
		if entries[i].Name == target {
			return &entries[i], nil
		}
	}
	clean := filepath.Clean(target)
	for i := range entries {
		if entries[i].Path == clean || entries[i].Path == target {
			return &entries[i], nil
		}
	}
	low := strings.ToLower(target)
	var hits []int
	for i := range entries {
		if strings.Contains(strings.ToLower(entries[i].Name), low) || strings.Contains(strings.ToLower(entries[i].Path), low) {
			hits = append(hits, i)
		}
	}
	if len(hits) == 1 {
		return &entries[hits[0]], nil
	}
	if len(hits) > 1 {
		return nil, fmt.Errorf("“%s”匹配到多个日志：%s，请写得更精确", target, entryNames(entries, hits))
	}
	if fi, err := os.Stat(target); err == nil && !fi.IsDir() {
		e := Entry{Name: filepath.Base(target), Path: target}
		return &e, nil
	}
	return nil, fmt.Errorf("未找到日志：%s（可用：%s）", target, entryNames(entries, nil))
}

func entryNames(entries []Entry, idx []int) string {
	var names []string
	for i, e := range entries {
		if idx != nil {
			found := false
			for _, k := range idx {
				if k == i {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		names = append(names, e.Name)
	}
	if len(names) == 0 {
		return "（配置为空，请先在配置中登记日志绝对路径）"
	}
	return strings.Join(names, "、")
}

// printOnce 输出纯文本快照：末尾若干行 / 关键词过滤 / 从指定时间开始。
func printOnce(cfg *Config, e Entry, n int, grep, at string) {
	s := OpenSource(e.Path, cfg)
	defer s.Close()
	if !s.exists {
		fmt.Fprintf(os.Stderr, "无法打开日志：%s\n", e.Path)
		os.Exit(1)
	}
	if n <= 0 {
		n = 24
	}
	expr := ParseExpr(grep)
	fmt.Printf("名称: %s\n路径: %s\n大小: %d 字节\n", e.Name, e.Path, s.fileSize)
	if !expr.Empty() {
		fmt.Printf("关键词: %s\n", expr.raw)
	}
	var out []string
	if strings.TrimSpace(at) != "" {
		t, ok := parseTimeInput(at, time.Now())
		if !ok {
			fmt.Fprintf(os.Stderr, "时间格式无法识别：%s\n", at)
			os.Exit(1)
		}
		off, ok := s.findTime(t)
		if !ok {
			fmt.Fprintf(os.Stderr, "该时间之后没有日志：%s\n", at)
			os.Exit(1)
		}
		s.loadFrom(off)
		fmt.Printf("起始时间: %s（文件偏移 %d）\n", t.Format("2006-01-02 15:04:05"), off)
		for _, l := range s.ring {
			if expr.Empty() || expr.Match(l.text) {
				out = append(out, l.text)
				if len(out) >= n {
					break
				}
			}
		}
	} else {
		for _, l := range s.ring {
			if expr.Empty() || expr.Match(l.text) {
				out = append(out, l.text)
			}
		}
		if len(out) > n {
			out = out[len(out)-n:]
		}
	}
	fmt.Printf("----- 输出 %d 行 -----\n", len(out))
	for _, l := range out {
		fmt.Println(l)
	}
}
