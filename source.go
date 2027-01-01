package main

import (
	"bytes"
	"io"
	"os"
)

// Line 是内存中的一行日志。
type Line struct {
	text    string // 已做制表符展开、控制字符清理
	off     int64  // 行首在文件中的字节偏移（唯一标识一行）
	end     int64  // 行尾之后（含换行）的字节偏移
	partial bool   // 文件末尾尚未换行的残行
}

// LogSource 是单个日志文件的数据源：只读、分块读取、环形缓冲，不把整个文件读进内存。
type LogSource struct {
	path     string
	timeFmt  string
	chunk    int // 单次读取块大小（字节）
	maxLines int // 跟随模式保留行数

	f    *os.File
	info os.FileInfo

	ring     []Line
	bufStart int64 // ring[0] 所在文件偏移
	bufEnd   int64 // 已消费到的文件偏移（不含末尾未换行的残行会回退）
	fileSize int64
	exists   bool
	ver      uint64 // 行缓冲变更计数（界面过滤结果缓存的失效依据）
}

func OpenSource(path string, cfg *Config) *LogSource {
	maxLines := defaultMaxLines
	chunkKB := defaultChunkKB
	timeFmt := ""
	if cfg != nil {
		if cfg.MaxBufferLines > 0 {
			maxLines = cfg.MaxBufferLines
		}
		if cfg.ReadChunkKB > 0 {
			chunkKB = cfg.ReadChunkKB
		}
		timeFmt = cfg.TimeFormat
	}
	s := &LogSource{path: path, timeFmt: timeFmt, maxLines: maxLines, chunk: chunkKB * 1024}
	s.loadTail()
	return s
}

func (s *LogSource) Close() {
	if s.f != nil {
		s.f.Close()
		s.f = nil
	}
}

// splitLines 把一块字节拆成行，行偏移以 base 为起点。
func splitLines(data []byte, base int64) []Line {
	out := make([]Line, 0, 64)
	off := base
	for len(data) > 0 {
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			out = append(out, Line{text: sanitizeText(data), off: off, end: off + int64(len(data)), partial: true})
			break
		}
		raw := data[:idx]
		for len(raw) > 0 && raw[len(raw)-1] == '\r' {
			raw = raw[:len(raw)-1]
		}
		out = append(out, Line{text: sanitizeText(raw), off: off, end: off + int64(idx+1)})
		off += int64(idx + 1)
		data = data[idx+1:]
	}
	return out
}

// sanitizeText 展开制表符并剔除控制字符，其余字节（含 UTF-8 中文）原样保留。
func sanitizeText(raw []byte) string {
	var b bytes.Buffer
	b.Grow(len(raw) + 8)
	for _, c := range raw {
		switch {
		case c == '\t':
			b.WriteString("    ")
		case c < 0x20:
			// 丢弃控制字符
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// scanFileMatches 顺序扫描整个文件，按文件顺序产出命中行的行首偏移。
// 扫描使用独立文件句柄，不修改 LogSource；done 关闭表示扫描正常结束、读取失败或已取消。
func scanFileMatches(path string, expr *Expr, cancel <-chan struct{}) (hits <-chan int64, done <-chan struct{}) {
	hitCh := make(chan int64, 64)
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		f, err := os.Open(path)
		if err != nil {
			return
		}
		defer f.Close()

		const chunkSize = 256 * 1024
		buf := make([]byte, chunkSize)
		var tail []byte // 跨块保留尚未换行的残行
		var lineOff int64
		emit := func(lines []Line) bool {
			for _, line := range lines {
				if !expr.Match(line.text) {
					continue
				}
				select {
				case hitCh <- line.off:
				case <-cancel:
					return false
				}
			}
			return true
		}

		for {
			select {
			case <-cancel:
				return
			default:
			}
			n, readErr := f.Read(buf)
			if n > 0 {
				tail = append(tail, buf[:n]...)
				if idx := bytes.LastIndexByte(tail, '\n'); idx >= 0 {
					lines := splitLines(tail[:idx+1], lineOff)
					if !emit(lines) {
						return
					}
					lineOff += int64(idx + 1)
					tail = append(tail[:0], tail[idx+1:]...)
				}
			}
			if readErr != nil {
				if readErr == io.EOF && len(tail) > 0 {
					// 文件末尾没有换行时，最后一条残行也参与匹配。
					emit(splitLines(tail, lineOff))
				}
				return
			}
		}
	}()
	return hitCh, doneCh
}

// loadTail 从文件尾部倒着按块读，只保留最近的 maxLines 行。
func (s *LogSource) loadTail() {
	s.ring = s.ring[:0]
	fi, err := os.Stat(s.path)
	if err != nil {
		s.exists = false
		return
	}
	f, err := os.Open(s.path)
	if err != nil {
		s.exists = false
		return
	}
	if s.f != nil {
		s.f.Close()
	}
	s.f = f
	s.info = fi
	s.exists = true
	s.fileSize = fi.Size()
	size := fi.Size()
	if size <= 0 {
		s.bufStart, s.bufEnd = 0, 0
		return
	}
	// 从尾部按块向前数行，确定起始偏移
	startOff := size
	count := 0
	for startOff > 0 && count < s.maxLines {
		st := startOff - int64(s.chunk)
		if st < 0 {
			st = 0
		}
		buf := make([]byte, startOff-st)
		n, _ := f.ReadAt(buf, st)
		buf = buf[:n]
		count += bytes.Count(buf, []byte("\n"))
		startOff = st
	}
	if startOff > 0 {
		// 对齐到下一行行首
		buf := make([]byte, s.chunk)
		n, _ := f.ReadAt(buf, startOff)
		if idx := bytes.IndexByte(buf[:n], '\n'); idx >= 0 {
			startOff += int64(idx + 1)
		}
	}
	data := make([]byte, size-startOff)
	n, _ := f.ReadAt(data, startOff)
	data = data[:n]
	lines := splitLines(data, startOff)
	if len(lines) > s.maxLines {
		lines = lines[len(lines)-s.maxLines:]
	}
	s.ring = append(s.ring, lines...)
	if len(s.ring) > 0 {
		s.bufStart = s.ring[0].off
	} else {
		s.bufStart = startOff
	}
	s.bufEnd = startOff + int64(n)
	s.ver++
}

// poll 检查文件变化并增量追加新行。返回新增行数；reloaded 表示发生了轮转/重置/突增，已整块重载。
func (s *LogSource) poll() (added int, reloaded bool) {
	fi, err := os.Stat(s.path)
	if err != nil {
		return 0, false
	}
	if !s.exists || s.f == nil || s.info == nil || !os.SameFile(s.info, fi) || fi.Size() < s.bufEnd {
		s.loadTail()
		return 0, true
	}
	size := fi.Size()
	if size <= s.bufEnd {
		return 0, false
	}
	if size-s.bufEnd > int64(s.chunk)*8 {
		// 增量过大（日志突增）：直接重载尾部，避免一次吃掉太多
		s.loadTail()
		return 0, true
	}
	// 尾部若有未换行的残行：回退到残行起点重新读
	if n := len(s.ring); n > 0 && s.ring[n-1].partial {
		s.bufEnd = s.ring[n-1].off
		s.ring = s.ring[:n-1]
	}
	buf := make([]byte, size-s.bufEnd)
	n, _ := s.f.ReadAt(buf, s.bufEnd)
	if n <= 0 {
		return 0, false
	}
	buf = buf[:n]
	newLines := splitLines(buf, s.bufEnd)
	s.bufEnd += int64(n)
	s.fileSize = size
	s.ring = append(s.ring, newLines...)
	s.ver++
	return len(newLines), false
}

// trimHead 把行缓冲截回到 maxLines 行（跟随模式下使用）。
// 批量截断：多留 1/4 余量，减少大数组搬移频率。
func (s *LogSource) trimHead() {
	limit := s.maxLines + s.maxLines/4
	if len(s.ring) <= limit {
		return
	}
	drop := len(s.ring) - s.maxLines
	s.ring = append(s.ring[:0], s.ring[drop:]...)
	s.bufStart = s.ring[0].off
	s.ver++
}

// loadBefore 向文件更早处补读一块，插到行缓冲前面。返回新插入的行数。
func (s *LogSource) loadBefore() int {
	if s.f == nil || s.bufStart <= 0 {
		return 0
	}
	if len(s.ring) >= 2*s.maxLines {
		return 0
	}
	st := s.bufStart - int64(s.chunk)
	if st < 0 {
		st = 0
	}
	buf := make([]byte, s.bufStart-st)
	n, _ := s.f.ReadAt(buf, st)
	if n <= 0 {
		return 0
	}
	buf = buf[:n]
	startOff := st
	if st > 0 {
		idx := bytes.IndexByte(buf, '\n')
		if idx < 0 {
			// 整块没有换行（超长行），放弃继续往前
			s.bufStart = st
			return 0
		}
		buf = buf[idx+1:]
		startOff = st + int64(idx+1)
	}
	lines := splitLines(buf, startOff)
	if len(lines) == 0 {
		return 0
	}
	newRing := make([]Line, 0, len(lines)+len(s.ring))
	newRing = append(newRing, lines...)
	newRing = append(newRing, s.ring...)
	s.ring = newRing
	s.bufStart = startOff
	s.ver++
	return len(lines)
}

// loadFrom 从指定文件偏移开始读取 maxLines 行，替换行缓冲（时间跳转用）。
func (s *LogSource) loadFrom(off int64) {
	if s.f == nil {
		s.loadTail()
		if s.f == nil {
			return
		}
	}
	fi, err := s.f.Stat()
	if err != nil {
		return
	}
	size := fi.Size()
	if off < 0 {
		off = 0
	}
	if off > size {
		off = size
	}
	s.ring = s.ring[:0]
	maxBytes := int64(s.maxLines)*2048 + int64(s.chunk)
	if maxBytes > 64<<20 {
		maxBytes = 64 << 20
	}
	end := off + maxBytes
	if end > size {
		end = size
	}
	data := make([]byte, end-off)
	n, _ := s.f.ReadAt(data, off)
	data = data[:n]
	lines := splitLines(data, off)
	if len(lines) > s.maxLines {
		lines = lines[:s.maxLines]
	}
	s.ring = append(s.ring, lines...)
	s.fileSize = size
	s.info = fi
	if len(s.ring) > 0 {
		s.bufStart = s.ring[0].off
		s.bufEnd = s.ring[len(s.ring)-1].end
	} else {
		s.bufStart = off
		s.bufEnd = off
	}
	s.ver++
}
