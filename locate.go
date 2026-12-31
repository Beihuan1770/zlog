package main

import (
	"bytes"
	"os"
	"strings"
	"time"
)

// 内置的时间戳格式（行首），先长后短避免前缀误匹配。
var builtinTimeLayouts = []string{
	"2006-01-02 15:04:05.000",
	"2006-01-02 15:04:05,000",
	"2006-01-02 15:04:05.000000",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04:05.000Z07:00",
	"2006-01-02T15:04:05Z07:00",
	"2006-01-02T15:04:05.000",
	"2006-01-02T15:04:05",
	"2006/01/02 15:04:05.000",
	"2006/01/02 15:04:05",
	"2006-01-02T15:04:05,000Z07:00",
}

// parseLineTime 解析行首时间戳；custom 非空时只用自定义布局。
func parseLineTime(line, custom string) (time.Time, bool) {
	if len(line) == 0 || line[0] < '0' || line[0] > '9' {
		return time.Time{}, false
	}
	if custom != "" {
		return tryLayout(line, custom)
	}
	for _, l := range builtinTimeLayouts {
		if t, ok := tryLayout(line, l); ok {
			return t, true
		}
	}
	return time.Time{}, false
}

func tryLayout(line, layout string) (time.Time, bool) {
	if len(line) < len(layout) {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation(layout, line[:len(layout)], time.Local)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// alignBack 把偏移对齐到它所在行的行首。
func alignBack(f *os.File, off int64) int64 {
	if off <= 0 {
		return 0
	}
	const back = 4096
	st := off - back
	if st < 0 {
		st = 0
	}
	buf := make([]byte, off-st)
	n, _ := f.ReadAt(buf, st)
	buf = buf[:n]
	if idx := bytes.LastIndexByte(buf, '\n'); idx >= 0 {
		return st + int64(idx) + 1
	}
	if st == 0 {
		return 0
	}
	return off
}

// lineTimeAt 返回 off 所在行（或其后最近可解析时间的行）的时间与行首偏移。
func lineTimeAt(f *os.File, size, off int64, custom string) (time.Time, int64, bool) {
	start := alignBack(f, off)
	pos := start
	const win = 32768
	for pos < size {
		buf := make([]byte, win)
		n, _ := f.ReadAt(buf, pos)
		if n <= 0 {
			break
		}
		if t, ls, ok := firstTimeInChunk(buf[:n], pos, custom); ok {
			return t, ls, true
		}
		if n < win {
			break
		}
		pos += int64(n)
		if pos-start > 1<<20 {
			break
		}
	}
	return time.Time{}, 0, false
}

func firstTimeInChunk(buf []byte, base int64, custom string) (time.Time, int64, bool) {
	i := 0
	for i < len(buf) {
		j := bytes.IndexByte(buf[i:], '\n')
		var line []byte
		var next int
		if j < 0 {
			line = buf[i:]
			next = len(buf)
		} else {
			line = buf[i : i+j]
			next = i + j + 1
		}
		if t, ok := parseLineTime(string(line), custom); ok {
			return t, base + int64(i), true
		}
		if j < 0 {
			break
		}
		i = next
	}
	return time.Time{}, 0, false
}

// findTime 在文件中二分定位：返回时间 >= target 的第一行行首偏移；找不到返回 false。
func (s *LogSource) findTime(target time.Time) (int64, bool) {
	if s.f == nil {
		return 0, false
	}
	fi, err := s.f.Stat()
	if err != nil {
		return 0, false
	}
	size := fi.Size()
	if size == 0 {
		return 0, false
	}
	t0, _, ok := lineTimeAt(s.f, size, 0, s.timeFmt)
	if !ok {
		return 0, false
	}
	if !target.After(t0) {
		return 0, true
	}
	lo, hi := int64(0), size
	ans := int64(-1)
	for lo < hi {
		mid := lo + (hi-lo)/2
		t, ls, ok := lineTimeAt(s.f, size, mid, s.timeFmt)
		if !ok {
			hi = mid
			continue
		}
		if !t.Before(target) {
			ans = ls
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	if ans < 0 {
		return 0, false
	}
	return ans, true
}

// parseTimeInput 解析用户输入的跳转时间：支持只写时分秒（按今天）或完整日期时间。
func parseTimeInput(s string, now time.Time) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	full := []string{
		"2006-01-02 15:04:05.000",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
		"2006/01/02 15:04:05",
		"2006/01/02 15:04",
		"2006/01/02",
		"2006-01-02T15:04:05",
	}
	for _, l := range full {
		if t, err := time.ParseInLocation(l, s, time.Local); err == nil {
			return t, true
		}
	}
	part := []string{"15:04:05.000", "15:04:05", "15:04"}
	for _, l := range part {
		if t, err := time.ParseInLocation(l, s, time.Local); err == nil {
			return time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.Local), true
		}
	}
	return time.Time{}, false
}
