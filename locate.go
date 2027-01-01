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

const syslogTimeLayout = "Jan _2 15:04:05"

// parseLineTime 解析行首时间戳；custom 非空时只用自定义布局，modTime 用于推断 syslog 年份。
func parseLineTime(line, custom string, modTime time.Time) (time.Time, bool) {
	if len(line) == 0 {
		return time.Time{}, false
	}
	// 兼容时间戳被方括号包裹的常见格式：[2027-01-01 22:00:00] ERROR ...
	if line[0] == '[' {
		if end := strings.IndexByte(line, ']'); end > 1 {
			return parseLineTime(line[1:end], custom, modTime)
		}
		return time.Time{}, false
	}
	if custom != "" {
		return tryLayout(line, custom)
	}
	if isDigit(line[0]) {
		if t, ok := parseNginxLineTime(line); ok {
			return t, true
		}
		for _, l := range builtinTimeLayouts {
			if t, ok := tryLayout(line, l); ok {
				return t, true
			}
		}
		return time.Time{}, false
	}
	return parseSyslogLineTime(line, modTime)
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

// parseSyslogLineTime 解析英文月、空格填充日且无年份的 syslog 行首时间。
func parseSyslogLineTime(line string, modTime time.Time) (time.Time, bool) {
	if len(line) < len(syslogTimeLayout)-1 || line[3] != ' ' {
		return time.Time{}, false
	}
	if _, ok := englishMonth(line[:3]); !ok {
		return time.Time{}, false
	}

	// 标准格式长 15 字节；允许单位数日前只保留一个空格，此时长 14 字节。
	prefixLen := 0
	switch {
	case line[4] == ' ':
		if !isDigit(line[5]) || line[6] != ' ' {
			return time.Time{}, false
		}
		prefixLen = len(syslogTimeLayout)
	case isDigit(line[4]):
		switch {
		case line[5] == ' ':
			prefixLen = len(syslogTimeLayout) - 1
		case isDigit(line[5]) && line[6] == ' ':
			prefixLen = len(syslogTimeLayout)
		default:
			return time.Time{}, false
		}
	default:
		return time.Time{}, false
	}
	if len(line) < prefixLen || (len(line) > prefixLen && !isTimeBoundary(line[prefixLen])) {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation(syslogTimeLayout, line[:prefixLen], time.Local)
	if err != nil {
		return time.Time{}, false
	}
	year := modTime.Year()
	if t.Month() > modTime.Month() {
		year--
	}
	return time.Date(year, t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.Local), true
}

// parseNginxLineTime 解析 dd/月/yyyy:HH:MM:SS，月份支持中文 N月或英文三字母简写。
func parseNginxLineTime(line string) (time.Time, bool) {
	if len(line) < 20 || !isDigit(line[0]) || !isDigit(line[1]) || line[2] != '/' {
		return time.Time{}, false
	}
	day := int(line[0]-'0')*10 + int(line[1]-'0')
	var month time.Month
	yearStart := 0
	if isDigit(line[3]) {
		i := 3
		monthNum := int(line[i] - '0')
		i++
		if isDigit(line[i]) {
			monthNum = monthNum*10 + int(line[i]-'0')
			i++
		}
		if monthNum < 1 || monthNum > 12 || i+4 > len(line) || line[i:i+3] != "月" || line[i+3] != '/' {
			return time.Time{}, false
		}
		month = time.Month(monthNum)
		yearStart = i + 4
	} else {
		if line[6] != '/' {
			return time.Time{}, false
		}
		var ok bool
		month, ok = englishMonth(line[3:6])
		if !ok {
			return time.Time{}, false
		}
		yearStart = 7
	}

	// 年份及后续时分秒固定为 yyyy:HH:MM:SS，共 13 字节。
	if len(line) < yearStart+13 || line[yearStart+4] != ':' || line[yearStart+7] != ':' || line[yearStart+10] != ':' {
		return time.Time{}, false
	}
	year, ok := parseDigits(line[yearStart : yearStart+4])
	if !ok {
		return time.Time{}, false
	}
	hour, ok := parseDigits(line[yearStart+5 : yearStart+7])
	if !ok {
		return time.Time{}, false
	}
	minute, ok := parseDigits(line[yearStart+8 : yearStart+10])
	if !ok {
		return time.Time{}, false
	}
	second, ok := parseDigits(line[yearStart+11 : yearStart+13])
	if !ok {
		return time.Time{}, false
	}
	end := yearStart + 13
	if len(line) > end && !isTimeBoundary(line[end]) {
		return time.Time{}, false
	}
	t := time.Date(year, month, day, hour, minute, second, 0, time.Local)
	if t.Year() != year || t.Month() != month || t.Day() != day || t.Hour() != hour || t.Minute() != minute || t.Second() != second {
		return time.Time{}, false
	}
	return t, true
}

// englishMonth 返回大小写不敏感的英文月份简写。
func englishMonth(s string) (time.Month, bool) {
	if len(s) != 3 {
		return 0, false
	}
	var key [3]byte
	for i := 0; i < 3; i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		key[i] = c
	}
	switch key {
	case [3]byte{'j', 'a', 'n'}:
		return time.January, true
	case [3]byte{'f', 'e', 'b'}:
		return time.February, true
	case [3]byte{'m', 'a', 'r'}:
		return time.March, true
	case [3]byte{'a', 'p', 'r'}:
		return time.April, true
	case [3]byte{'m', 'a', 'y'}:
		return time.May, true
	case [3]byte{'j', 'u', 'n'}:
		return time.June, true
	case [3]byte{'j', 'u', 'l'}:
		return time.July, true
	case [3]byte{'a', 'u', 'g'}:
		return time.August, true
	case [3]byte{'s', 'e', 'p'}:
		return time.September, true
	case [3]byte{'o', 'c', 't'}:
		return time.October, true
	case [3]byte{'n', 'o', 'v'}:
		return time.November, true
	case [3]byte{'d', 'e', 'c'}:
		return time.December, true
	}
	return 0, false
}

func parseDigits(s string) (int, bool) {
	n := 0
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return 0, false
		}
		n = n*10 + int(s[i]-'0')
	}
	return n, true
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func isTimeBoundary(c byte) bool {
	return c == ' ' || c == '\t'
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
func lineTimeAt(f *os.File, size, off int64, custom string, modTime time.Time) (time.Time, int64, bool) {
	start := alignBack(f, off)
	pos := start
	const win = 32768
	for pos < size {
		buf := make([]byte, win)
		n, _ := f.ReadAt(buf, pos)
		if n <= 0 {
			break
		}
		if t, ls, ok := firstTimeInChunk(buf[:n], pos, custom, modTime); ok {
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

func firstTimeInChunk(buf []byte, base int64, custom string, modTime time.Time) (time.Time, int64, bool) {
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
		if t, ok := parseLineTime(string(line), custom, modTime); ok {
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
	// syslog 没有年份，优先使用打开文件时记录的 ModTime 推断。
	modTime := fi.ModTime()
	if s.info != nil {
		modTime = s.info.ModTime()
	}
	t0, _, ok := lineTimeAt(s.f, size, 0, s.timeFmt, modTime)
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
		t, ls, ok := lineTimeAt(s.f, size, mid, s.timeFmt, modTime)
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

// findTimeOrMsg 按时间定位；失败时返回可直接展示的中文原因（区分「格式不支持」与「超出范围」）。
func (s *LogSource) findTimeOrMsg(target time.Time) (int64, string) {
	off, ok := s.findTime(target)
	if ok {
		return off, ""
	}
	if s.f == nil {
		return 0, "无法打开日志文件进行时间定位"
	}
	fi, err := s.f.Stat()
	if err != nil {
		return 0, "读取日志状态失败：" + err.Error()
	}
	if _, _, ok := lineTimeAt(s.f, fi.Size(), 0, s.timeFmt, fi.ModTime()); !ok {
		return 0, "无法识别行首时间格式，可在配置里用 time_format 指定（如 \"2006-01-02 15:04:05\"）"
	}
	return 0, "该时间之后没有日志：" + target.Format("01-02 15:04:05")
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
