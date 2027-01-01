package main

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	runewidth "github.com/mattn/go-runewidth"
	"golang.org/x/term"
)

var (
	titleStyle    = style{fg: "231", bg: "24", bold: true}
	selectedStyle = style{fg: "231", bg: "24"}
	dimStyle      = style{fg: "244"}
	cyanStyle     = style{fg: "36"}
	greenStyle    = style{fg: "32"}
	yellowStyle   = style{fg: "33"}
	redStyle      = style{fg: "31"}
	magentaStyle  = style{fg: "205"}

	// 关键词高亮配色（亮黄 / 亮青 / 亮粉 / 亮绿）
	hlStyles = []style{
		{fg: "226", bold: true},
		{fg: "51", bold: true},
		{fg: "201", bold: true},
		{fg: "118", bold: true},
	}
)

// levelStyle 按日志级别给整行着基础色：错误红、警告黄、DEBUG 粉、其余默认白。
func levelStyle(text string) style {
	switch {
	case strings.Contains(text, "ERROR"):
		return redStyle
	case strings.Contains(text, "WARN"):
		return yellowStyle
	case strings.Contains(text, "DEBUG"):
		return magentaStyle
	default:
		return style{}
	}
}

// Model 是 zlog 的界面状态。
type Model struct {
	cfg     *Config
	entries []Entry

	// cfgPath 是实际命中的配置文件路径（空串表示按默认路径查找）；
	// lastScan 是上次重新扫描日志清单的时间
	cfgPath  string
	lastScan time.Time

	width, height int

	// 列表页状态
	sel           int
	listSearch    string
	listSearching bool

	// 查看页状态
	src        *LogSource
	cur        *Entry
	follow     bool
	topOff     int64
	unread     int
	expr       *Expr
	filterOnly bool

	// 全文件搜索状态（结果通道随每次搜索独立创建，避免旧扫描污染新状态）
	searchKey     string
	searchHits    []int64
	searchHitIdx  int
	searchCurOff  int64 // 当前定位到的命中行偏移（-1 表示尚未定位）
	searchRunning bool
	searchCancel  chan struct{}
	searchHitCh   <-chan int64
	searchDoneCh  <-chan struct{}

	// 输入（0 无 / 1 筛选关键词 / 2 时间）
	inputMode int
	input     string

	showHelp bool
	notice   string
	noticeAt time.Time

	// 过滤结果缓存（行缓冲或表达式变化时失效）
	visKey string
	visVer uint64
	vis    []int

	// 上一帧渲染内容，用于行级差异重绘
	prev []string

	// 上一帧实际显示的日志条数（长行折行后一屏条数变少），用作翻页步长
	lastPageLogs int
}

func NewModel(cfg *Config, entries []Entry, cfgPath string) *Model {
	m := &Model{cfg: cfg, cfgPath: cfgPath, entries: entries, width: 100, height: 30, follow: true, lastScan: time.Now()}
	m.refreshEntries()
	return m
}

func (m *Model) refreshEntries() {
	for i := range m.entries {
		if fi, err := os.Stat(m.entries[i].Path); err == nil {
			m.entries[i].Size = fi.Size()
			m.entries[i].Mod = fi.ModTime()
			m.entries[i].Exists = !fi.IsDir()
		} else {
			m.entries[i].Size = 0
			m.entries[i].Mod = time.Time{}
			m.entries[i].Exists = false
		}
	}
}

// scanInterval 是列表页重新展开配置（自动发现新日志文件）的间隔。
const scanInterval = 2 * time.Second

// selectedPath 返回当前选中条目（按列表页可见项）的路径；没有合法选中项时返回空串。
func (m *Model) selectedPath() string {
	items := m.listVisible()
	if m.sel < 0 || m.sel >= len(items) {
		return ""
	}
	return m.entries[items[m.sel]].Path
}

// restoreSel 在条目清单变化后按路径恢复选中项；匹配不到则把 m.sel 夹到合法范围。
func (m *Model) restoreSel(path string) {
	items := m.listVisible()
	if path != "" {
		for pos, idx := range items {
			if m.entries[idx].Path == path {
				m.sel = pos
				return
			}
		}
	}
	if m.sel >= len(items) {
		m.sel = len(items) - 1
	}
	if m.sel < 0 {
		m.sel = 0
	}
}

// rescanEntries 重新展开配置并与现有清单按 Path 做 diff：
// 已有的保留（顺序不变）、新增的追加、消失的移除，并刷新大小/修改时间。
// 返回新增条数、减少条数，以及是否有元数据变化（用于决定是否重绘）。
func (m *Model) rescanEntries() (added, removed int, metaChanged bool) {
	fresh := expandEntries(m.cfg)
	want := make(map[string]bool, len(fresh))
	for _, e := range fresh {
		want[e.Path] = true
	}
	old := m.entries
	prev := make(map[string]Entry, len(old))
	for _, e := range old {
		prev[e.Path] = e
	}
	next := make([]Entry, 0, len(fresh))
	seen := make(map[string]bool, len(fresh))
	for _, e := range old {
		if !want[e.Path] {
			removed++
			continue
		}
		if seen[e.Path] {
			continue
		}
		seen[e.Path] = true
		next = append(next, e)
	}
	for _, e := range fresh {
		if seen[e.Path] {
			continue
		}
		seen[e.Path] = true
		next = append(next, e)
		added++
	}
	m.entries = next
	m.refreshEntries()
	for _, e := range m.entries {
		if p, ok := prev[e.Path]; ok && (p.Size != e.Size || p.Exists != e.Exists || !p.Mod.Equal(e.Mod)) {
			metaChanged = true
			break
		}
	}
	return added, removed, metaChanged
}

// reloadConfig 重新读取配置文件并重建日志清单（R 键）。
// 失败时保持现状；成功时更新配置与清单，保留选中项与搜索词。
// 正在查看的日志若仍在新配置中，则保留查看页不重新打开（新配置在重新打开日志后生效）；
// 若已不在配置中，则关闭数据源并退回列表页。
func (m *Model) reloadConfig() {
	cfg, _, err := loadConfig(m.cfgPath)
	if err != nil {
		m.setNotice("配置错误：" + err.Error())
		return
	}
	selPath := m.selectedPath()
	search, searching := m.listSearch, m.listSearching
	curPath := ""
	if m.cur != nil {
		curPath = m.cur.Path
	}

	m.cfg = cfg
	m.entries = expandEntries(cfg)
	m.refreshEntries()
	m.lastScan = time.Now()
	m.restoreSel(selPath)

	if m.src != nil && curPath != "" {
		for i := range m.entries {
			if m.entries[i].Path == curPath {
				m.cur = &m.entries[i]
				m.setNotice(fmt.Sprintf("配置已重载，共 %d 个日志；新配置将在重新打开日志后生效", len(m.entries)))
				return
			}
		}
		// 当前日志已不在配置中：退回列表页（关闭数据源）
		m.backToList()
		m.listSearch, m.listSearching = search, searching
		m.restoreSel(selPath)
		m.setNotice(fmt.Sprintf("配置已重载，共 %d 个日志；当前日志已不在配置中，已返回列表", len(m.entries)))
		return
	}
	m.setNotice(fmt.Sprintf("配置已重载，共 %d 个日志", len(m.entries)))
}

func (m *Model) resize(w, h int) {
	if w < 20 {
		w = 20
	}
	if h < 4 {
		h = 4
	}
	m.width, m.height = w, h
	m.prev = nil // 尺寸变化后强制全量重绘
}

func (m *Model) bodyHeight() int {
	h := m.height - 3
	if h < 1 {
		h = 1
	}
	return h
}

func (m *Model) setNotice(s string) {
	m.notice = s
	m.noticeAt = time.Now()
}

// runTUI 进入备用屏幕与 raw 模式，运行事件循环，退出时恢复终端。
func runTUI(m *Model) error {
	signal.Ignore(syscall.SIGTTOU, syscall.SIGTTIN)

	inFd := int(os.Stdin.Fd())
	outFd := int(os.Stdout.Fd())

	oldState, err := term.MakeRaw(inFd)
	if err != nil {
		return err
	}
	defer term.Restore(inFd, oldState)

	// 备用屏幕 + 隐藏光标 + 开启鼠标上报（滚轮事件交给 zlog 处理）
	_, _ = io.WriteString(os.Stdout, "\x1b[?1049h\x1b[?25l\x1b[2J\x1b[H\x1b[?1000h\x1b[?1006h")
	defer func() {
		_, _ = io.WriteString(os.Stdout, "\x1b[?1006l\x1b[?1000l\x1b[0m\x1b[?25h\x1b[?1049l")
	}()

	w, h, err := term.GetSize(outFd)
	if err != nil || w <= 0 || h <= 0 {
		w, h = 100, 30
	}
	m.resize(w, h)
	m.draw(os.Stdout)

	keys := make(chan keyEvent, 32)
	go readKeys(inFd, keys)

	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	defer m.resetSearch()

	for {
		select {
		case ev := <-keys:
			if m.handleKey(ev) {
				return nil
			}
			m.draw(os.Stdout)
		case <-winch:
			if nw, nh, err := term.GetSize(outFd); err == nil && nw > 0 && nh > 0 {
				m.resize(nw, nh)
			}
			m.draw(os.Stdout)
		case <-sigCh:
			return nil
		case off := <-m.searchHitCh:
			m.searchHits = append(m.searchHits, off)
		case <-m.searchDoneCh:
			m.finishSearch()
			m.draw(os.Stdout)
		case <-ticker.C:
			if m.tick() {
				m.draw(os.Stdout)
			}
		}
	}
}

// draw 行级差异重绘：只重写与上一帧不同的行，减少远程终端刷新量。
// 首帧或尺寸变化时全量绘制。
func (m *Model) draw(w io.Writer) {
	lines := m.View()
	var b strings.Builder
	if m.prev == nil || len(m.prev) != len(lines) {
		b.WriteString("\x1b[H")
		for i, line := range lines {
			b.WriteString("\x1b[2K")
			b.WriteString(line)
			if i < len(lines)-1 {
				b.WriteString("\r\n")
			}
		}
		b.WriteString("\x1b[J")
	} else if !m.drawShift(&b, lines) {
		for i, line := range lines {
			if m.prev[i] == line {
				continue
			}
			fmt.Fprintf(&b, "\x1b[%d;1H\x1b[2K", i+1)
			b.WriteString(line)
		}
	}
	if b.Len() > 0 {
		_, _ = io.WriteString(w, b.String())
	}
	m.prev = lines
}

// drawShift 利用终端的插入/删除行序列处理「正文区整体平移 N 行」的场景
// （逐行翻看、跟随追加若干行）：只重写新露出的 N 行和底栏，其余交给终端平移。
// 返回 true 表示已完成重绘；否则由调用方走逐行 diff。
func (m *Model) drawShift(b *strings.Builder, lines []string) bool {
	h := len(lines)
	bodyStart, bodyEnd := 2, h-2 // 正文区首尾行索引（0 起）
	if bodyEnd <= bodyStart {
		return false
	}
	maxN := bodyEnd - bodyStart
	// 内容整体上移 N 行（按 ↓ 或跟随新增）：新 lines[k] == 旧 prev[k+n]
	// 从大到小试 n：一次追加多行时也能命中最大平移量，避免退回全屏重写
	upN := 0
	for n := maxN; n >= 1; n-- {
		ok := true
		for k := bodyStart; k <= bodyEnd-n; k++ {
			if lines[k] != m.prev[k+n] {
				ok = false
				break
			}
		}
		if ok {
			upN = n
			break
		}
	}
	if upN > 0 {
		m.drawHeader(b, lines)
		if upN == 1 {
			fmt.Fprintf(b, "\x1b[%d;1H\x1b[M", bodyStart+1)
		} else {
			fmt.Fprintf(b, "\x1b[%d;1H\x1b[%dM", bodyStart+1, upN)
		}
		for k := bodyEnd - upN + 1; k <= bodyEnd; k++ {
			fmt.Fprintf(b, "\x1b[%d;1H\x1b[2K%s", k+1, lines[k])
		}
		fmt.Fprintf(b, "\x1b[%d;1H\x1b[2K%s", h, lines[h-1])
		return true
	}
	// 内容整体下移 N 行（按 ↑）：新 lines[k] == 旧 prev[k-n]
	downN := 0
	for n := maxN; n >= 1; n-- {
		ok := true
		for k := bodyStart + n; k <= bodyEnd; k++ {
			if lines[k] != m.prev[k-n] {
				ok = false
				break
			}
		}
		if ok {
			downN = n
			break
		}
	}
	if downN > 0 {
		m.drawHeader(b, lines)
		if downN == 1 {
			fmt.Fprintf(b, "\x1b[%d;1H\x1b[L", bodyStart+1)
		} else {
			fmt.Fprintf(b, "\x1b[%d;1H\x1b[%dL", bodyStart+1, downN)
		}
		for k := bodyStart; k < bodyStart+downN; k++ {
			fmt.Fprintf(b, "\x1b[%d;1H\x1b[2K%s", k+1, lines[k])
		}
		fmt.Fprintf(b, "\x1b[%d;1H\x1b[2K%s", h, lines[h-1])
		return true
	}
	return false
}

// drawHeader 重写有变化的标题行与信息行。
func (m *Model) drawHeader(b *strings.Builder, lines []string) {
	if lines[0] != m.prev[0] {
		fmt.Fprintf(b, "\x1b[1;1H\x1b[2K%s", lines[0])
	}
	if lines[1] != m.prev[1] {
		fmt.Fprintf(b, "\x1b[2;1H\x1b[2K%s", lines[1])
	}
}

func (m *Model) tick() bool {
	changed := false
	if m.notice != "" && time.Since(m.noticeAt) > 4*time.Second {
		m.notice = ""
		changed = true
	}
	if m.src == nil {
		// 列表页：定时重新展开配置，自动发现新产生的日志文件
		if time.Since(m.lastScan) < scanInterval {
			return changed
		}
		m.lastScan = time.Now()
		selPath := m.selectedPath()
		added, removed, metaChanged := m.rescanEntries()
		m.restoreSel(selPath)
		switch {
		case added > 0 && removed > 0:
			m.setNotice(fmt.Sprintf("新发现 %d 个日志，减少 %d 个", added, removed))
			return true
		case added > 0:
			m.setNotice(fmt.Sprintf("新发现 %d 个日志", added))
			return true
		case removed > 0:
			m.setNotice(fmt.Sprintf("减少 %d 个日志", removed))
			return true
		}
		if metaChanged {
			changed = true
		}
		return changed
	}
	// 暂停期间缓冲到硬上限后不再追加，避免内存无限增长
	if !m.follow && len(m.src.ring) >= 2*m.src.maxLines {
		return changed
	}
	added, reloaded, _ := m.src.poll()
	if reloaded {
		m.unread = 0
		if m.follow {
			m.topOff = 0
		}
		m.setNotice("检测到日志轮转/重置，已重新加载")
		return true
	}
	if added > 0 {
		if m.follow {
			m.src.trimHead()
			changed = true
		} else {
			m.unread += added
			changed = true
		}
	}
	// 全文件搜索进行中：定期刷新信息行的命中计数与「搜索中」状态
	if m.searchRunning {
		changed = true
	}
	return changed
}

func (m *Model) View() []string {
	out := make([]string, m.height)
	if m.showHelp {
		return m.viewHelp(out)
	}
	if m.src == nil {
		return m.viewList(out)
	}
	return m.viewLog(out)
}

// ---------- 列表页 ----------

func (m *Model) listVisible() []int {
	q := strings.ToLower(strings.TrimSpace(m.listSearch))
	var out []int
	for i, e := range m.entries {
		if q == "" || strings.Contains(strings.ToLower(e.Name), q) || strings.Contains(strings.ToLower(e.Path), q) {
			out = append(out, i)
		}
	}
	return out
}

// listDisplayRow 是列表页的一个显示行：日志条目、目录标题或组间空行。
type listDisplayRow struct {
	kind    int // 0 日志条目 / 1 目录标题 / 2 组间空行
	itemPos int // 日志条目在可见 items 中的位置（选择索引用）
	entry   int // 日志条目在 m.entries 中的索引
	header  string
}

// buildListRows 按配置项目录把可见日志分组成树：目录标题 + 缩进条目，组与组之间空一行。
// 展开顺序即配置顺序，同一配置项的日志连续，按 Group 是否变化切分组。
func (m *Model) buildListRows(items []int) []listDisplayRow {
	var rows []listDisplayRow
	lastGroup := ""
	started := false
	for pos, idx := range items {
		g := m.entries[idx].Group
		if !started || g != lastGroup {
			if started {
				rows = append(rows, listDisplayRow{kind: 2})
			}
			rows = append(rows, listDisplayRow{kind: 1, header: g})
			lastGroup = g
			started = true
		}
		rows = append(rows, listDisplayRow{kind: 0, itemPos: pos, entry: idx})
	}
	return rows
}

func (m *Model) viewList(out []string) []string {
	items := m.listVisible()
	if m.sel >= len(items) {
		m.sel = len(items) - 1
	}
	if m.sel < 0 {
		m.sel = 0
	}
	out[0] = titleStyle.Render(" zlog · 日志列表 ") + dimStyle.Render(fmt.Sprintf(" 共 %d 个日志 ", len(items)))
	nameW := m.listNameWidth(items)
	if m.height > 2 {
		out[1] = dimStyle.Render("     " + fitWidth("名称", nameW) + " " + fitRight("大小", 8) + " " + fitWidth("修改时间", 16) + " 路径")
	}
	rows := m.buildListRows(items)
	selRow := 0
	for i, r := range rows {
		if r.kind == 0 && r.itemPos == m.sel {
			selRow = i
			break
		}
	}
	capRows := m.height - 3
	if capRows < 1 {
		capRows = 1
	}
	start := 0
	if selRow >= capRows {
		start = selRow - capRows + 1
	}
	for k := 0; k < capRows; k++ {
		idx := start + k
		if idx >= len(rows) || 2+k >= m.height-1 {
			break
		}
		r := rows[idx]
		switch r.kind {
		case 0:
			out[2+k] = m.listRow(m.entries[r.entry], r.itemPos == m.sel, nameW)
		case 1:
			out[2+k] = cyanStyle.Bold(true).Render(truncateToWidth(" "+r.header, m.width))
		}
	}
	switch {
	case m.listSearching:
		out[m.height-1] = cyanStyle.Render(" 搜索: ") + m.listSearch + "▌"
	case m.notice != "":
		// 列表页也显示提示（新发现日志、配置已重载、配置错误等），否则用户看不到
		out[m.height-1] = cyanStyle.Render(truncateToWidth(" "+m.notice, m.width))
	case m.listSearch != "":
		out[m.height-1] = dimStyle.Render(truncateToWidth(" 搜索: "+m.listSearch+"   Esc 清除  ↑↓ 选择  Enter 查看  R 重载配置", m.width))
	default:
		out[m.height-1] = dimStyle.Render(truncateToWidth(" ↑↓ 选择  Enter 查看  / 搜索  R 重载配置  q 退出", m.width))
	}
	return out
}

// listNameWidth 按当前可见条目的名称计算名称列宽：尽量显示全，空间不够才截断。
func (m *Model) listNameWidth(items []int) int {
	const sizeW, timeW = 8, 16
	nameW := 8
	for _, idx := range items {
		if w := runewidth.StringWidth(m.entries[idx].Name); w > nameW {
			nameW = w
		}
	}
	if maxName := m.width * 45 / 100; nameW > maxName {
		nameW = maxName
	}
	// 名称列最多占 45%；若因此挤压路径列到 12 列以下，则再压缩名称列
	// （条目行前缀为 2 格树形缩进 + 2 格选中标记，共 4 列）
	if rest := m.width - (4 + nameW + 1 + sizeW + 1 + timeW + 1); rest < 12 {
		if nw := m.width - (4 + 1 + sizeW + 1 + timeW + 1 + 12); nw > 8 {
			nameW = nw
		} else {
			nameW = 8
		}
	}
	if nameW < 8 {
		nameW = 8
	}
	return nameW
}

func (m *Model) listRow(e Entry, selected bool, nameW int) string {
	const sizeW, timeW = 8, 16
	mark := "    "
	if selected {
		mark = "  > "
	}
	rest := m.width - (4 + nameW + 1 + sizeW + 1 + timeW + 1)
	if rest < 8 {
		rest = 8
	}
	name := fitWidth(e.Name, nameW)
	size := fitRight(humanSize(e.Size), sizeW)
	if !e.Exists {
		size = fitRight("缺失", sizeW)
	}
	mod := fitWidth("-", timeW)
	if !e.Mod.IsZero() {
		mod = fitWidth(e.Mod.Format("2006-01-02 15:04"), timeW)
	}
	path := fitWidth(e.Path, rest)
	raw := truncateToWidth(mark+name+" "+size+" "+mod+" "+path, m.width)
	if selected {
		return selectedStyle.Render(fitWidth(raw, m.width))
	}
	if !e.Exists {
		return redStyle.Render(raw)
	}
	return raw
}

// ---------- 查看页 ----------

// collectVisible 返回过滤模式下满足表达式的行索引；非过滤模式返回 nil 表示全部行。
// 结果按「表达式 + 行缓冲版本」缓存，避免每次按键/每帧重复扫描整个缓冲。
func (m *Model) collectVisible() []int {
	if m.src == nil || !m.filterOnly || m.expr.Empty() {
		return nil
	}
	if m.visKey == m.expr.raw && m.visVer == m.src.ver {
		return m.vis
	}
	vis := make([]int, 0, len(m.src.ring))
	for i := range m.src.ring {
		if m.expr.Match(m.src.ring[i].text) {
			vis = append(vis, i)
		}
	}
	m.visKey, m.visVer, m.vis = m.expr.raw, m.src.ver, vis
	return vis
}

func (m *Model) visibleCount(vis []int) int {
	if vis != nil {
		return len(vis)
	}
	if m.src == nil {
		return 0
	}
	return len(m.src.ring)
}

func (m *Model) rowOff(vis []int, idx int) int64 {
	if vis == nil {
		return m.src.ring[idx].off
	}
	return m.src.ring[vis[idx]].off
}

// computeStart 计算当前视口应显示的第一条日志行（可见列表索引），长行折行后按屏幕行铺满。
func (m *Model) computeStart(vis []int, bodyH int) int {
	n := m.visibleCount(vis)
	if n == 0 {
		return 0
	}
	maxStart := m.followStart(vis, bodyH)
	if m.follow {
		return maxStart
	}
	off := func(i int) int64 { return m.rowOff(vis, i) }
	i := sort.Search(n, func(i int) bool { return off(i) >= m.topOff })
	if i >= n {
		i = n - 1
	}
	if i > maxStart {
		i = maxStart
	}
	return i
}

// rowText 取可见列表中第 i 条日志的文本。
func (m *Model) rowText(vis []int, i int) string {
	if vis == nil {
		return m.src.ring[i].text
	}
	return m.src.ring[vis[i]].text
}

// wrappedHeight 估算一条日志折行后占的屏幕行数。
// text 含 "\n" 时按段求和：首段可用宽度为 width，续行段要留 2 格缩进，可用宽度为 width-2。
func (m *Model) wrappedHeight(text string) int {
	if m.width <= 0 {
		return 1
	}
	total := 0
	rest := text
	segIdx := 0
	for {
		seg := rest
		nl := strings.IndexByte(rest, '\n')
		if nl >= 0 {
			seg = rest[:nl]
		}
		avail := m.width
		if segIdx > 0 && avail > 3 {
			avail -= 2
		}
		w := runewidth.StringWidth(seg)
		n := (w + avail - 1) / avail
		if n < 1 {
			n = 1
		}
		total += n
		if nl < 0 {
			break
		}
		rest = rest[nl+1:]
		segIdx++
	}
	return total
}

// followStart 返回让「最后一条日志刚好显示在屏幕内」的起始日志行索引：
// 从尾部向前累计折行后的屏幕行数，达到 bodyH 即停。
func (m *Model) followStart(vis []int, bodyH int) int {
	n := m.visibleCount(vis)
	if n == 0 {
		return 0
	}
	used := 0
	start := 0
	for k := n - 1; k >= 0; k-- {
		used += m.wrappedHeight(m.rowText(vis, k))
		start = k
		if used >= bodyH {
			break
		}
	}
	return start
}

// pauseHere 从跟随状态原地进入暂停：视口保持当前画面不动。
func (m *Model) pauseHere() {
	if m.src == nil || !m.follow {
		return
	}
	vis := m.collectVisible()
	n := m.visibleCount(vis)
	st := m.computeStart(vis, m.bodyHeight())
	m.follow = false
	if n == 0 {
		m.topOff = 0
		return
	}
	if st >= n {
		st = n - 1
	}
	if st < 0 {
		st = 0
	}
	m.topOff = m.rowOff(vis, st)
}

// goBottom 重新拉取文件最新内容并恢复跟随。
func (m *Model) goBottom() {
	if m.src == nil {
		return
	}
	m.src.loadTail()
	m.follow = true
	m.unread = 0
	m.topOff = 0
}

// scroll 在暂停模式下滚动视口；向上越界时自动补读更早的日志块。
func (m *Model) scroll(delta int) {
	if m.src == nil {
		return
	}
	if m.follow {
		m.pauseHere()
	}
	for attempt := 0; attempt < 4; attempt++ {
		vis := m.collectVisible()
		bodyH := m.bodyHeight()
		n := m.visibleCount(vis)
		if n == 0 {
			return
		}
		st := m.computeStart(vis, bodyH)
		nxt := st + delta
		if nxt < 0 {
			if m.src.bufStart > 0 && m.src.loadBefore() > 0 {
				continue
			}
			nxt = 0
		}
		maxStart := m.followStart(vis, bodyH)
		if nxt > maxStart {
			nxt = maxStart
		}
		m.topOff = m.rowOff(vis, nxt)
		return
	}
}

func (m *Model) viewLog(out []string) []string {
	e := m.cur

	// 标题行：名称 + 路径 + 状态
	stateLabel := " 跟随中 "
	if !m.follow {
		if m.unread > 0 {
			stateLabel = fmt.Sprintf(" 已暂停 +%d 未读 ", m.unread)
		} else {
			stateLabel = " 已暂停 "
		}
	}
	styledState := greenStyle.Render(stateLabel)
	if !m.follow {
		styledState = yellowStyle.Render(stateLabel)
	}
	avail := m.width - runewidth.StringWidth(stateLabel) - 1
	if avail < 12 {
		avail = 12
	}
	titleTxt := truncateToWidth(" zlog · "+e.Name+" ", avail/3)
	pathTxt := truncateToWidth(" "+e.Path, avail-runewidth.StringWidth(titleTxt))
	out[0] = titleStyle.Render(titleTxt) + dimStyle.Render(pathTxt) + styledState

	// 日志区起止
	bodyH := m.bodyHeight()
	vis := m.collectVisible()
	n := m.visibleCount(vis)
	start := m.computeStart(vis, bodyH)

	// 日志内容（长行自动折行，一条日志可占多个屏幕行）
	disp := 0
	switch {
	case !m.src.exists:
		out[2] = redStyle.Render("  文件不存在或无法读取: " + e.Path)
	case n == 0:
		if !m.expr.Empty() && m.filterOnly {
			out[2] = dimStyle.Render("  没有匹配关键词的日志行")
		} else {
			out[2] = dimStyle.Render("  （暂无日志内容）")
		}
	default:
		row := 0
		for i := start; i < n && row < bodyH; i++ {
			segs := m.renderWrappedLine(m.rowText(vis, i), m.width)
			for _, s := range segs {
				if row >= bodyH {
					break
				}
				out[2+row] = s
				row++
			}
			disp++
		}
	}
	m.lastPageLogs = disp

	// 信息行
	var parts []string
	if !m.expr.Empty() {
		mode := "高亮"
		if m.filterOnly {
			mode = "仅匹配"
		}
		filterInfo := fmt.Sprintf("筛选: [%s] %s", m.expr.raw, mode)
		if m.filterOnly {
			filterInfo += fmt.Sprintf("（缓冲内 %d 行）", len(m.src.ring))
		}
		parts = append(parts, filterInfo)
		if m.searchKey == m.expr.raw && m.searchHits != nil {
			hitInfo := fmt.Sprintf("全文件命中 %d", len(m.searchHits))
			if m.searchRunning {
				hitInfo += "（搜索中）"
			}
			parts = append(parts, hitInfo)
		}
	}
	if m.notice != "" {
		parts = append(parts, m.notice)
	}
	if !m.follow && n > 0 && disp > 0 {
		parts = append(parts, fmt.Sprintf("缓冲 %d-%d / %d 行", start+1, start+disp, n))
	}
	out[1] = cyanStyle.Render(truncateToWidth(" "+strings.Join(parts, "  "), m.width))

	// 底栏
	switch m.inputMode {
	case 1:
		out[m.height-1] = cyanStyle.Render(" 筛选（只显示包含这些词的行，and 包含 / not 排除）: ") + m.input + "▌"
	case 2:
		out[m.height-1] = cyanStyle.Render(" 跳到时间（14:00 或 2026-12-31 14:00:00）: ") + m.input + "▌"
	default:
		hint := " 空格 暂停/跟随  ↑↓ PgUp PgDn 翻页  G 最新  / 筛选  n/N 命中  f 高亮  t 时间  c 清除  b 列表  R 重载配置  ? 帮助  q 退出"
		out[m.height-1] = dimStyle.Render(truncateToWidth(hint, m.width))
	}
	return out
}

// renderWrappedLine 把一条日志渲染为若干屏幕行（超宽自动折行，不截断）。
// text 内含 "\n"（多行日志的续行）时按段折行，续行段带 2 格缩进前缀。
func (m *Model) renderWrappedLine(text string, width int) []string {
	base := levelStyle(text)
	var hits []hit
	if !m.expr.Empty() {
		hits = m.expr.Hits(text)
	}
	return renderWrapped(text, base, hits, width)
}

// renderWrapped 按基础色与关键词命中区间渲染文本，并按 width 显示列折成多段。
// text 内含 "\n" 时按段处理：遇到 "\n" 强制换行，其后的续行段每行加 2 格缩进前缀、
// 可用宽度相应减 2（宽度不足 3 列时不缩进，避免把内容挤出屏幕宽度）。
// hits 是整条 text 的字节区间，跨 "\n" 仍然按字节索引着色。
func renderWrapped(text string, base style, hits []hit, width int) []string {
	if width <= 0 {
		return []string{""}
	}
	var lines []string
	var cur strings.Builder
	used := 0
	var segStyle style
	hasStyle := false
	var segBuf strings.Builder
	indent := "" // 当前段的缩进前缀（首段为空，续行段为 2 格）
	avail := width
	flushSeg := func() {
		if segBuf.Len() == 0 {
			return
		}
		cur.WriteString(segStyle.Render(segBuf.String()))
		segBuf.Reset()
	}
	endLine := func() {
		flushSeg()
		lines = append(lines, indent+cur.String())
		cur.Reset()
		used = 0
	}
	for i, r := range text {
		if r == '\n' {
			// 段结束：强制换行；后续段按续行渲染
			endLine()
			if width > 3 {
				indent = "  "
				avail = width - 2
			}
			continue
		}
		w := runewidth.RuneWidth(r)
		if w <= 0 {
			continue
		}
		if used+w > avail {
			endLine()
		}
		st := base
		for _, h := range hits {
			if i >= h.start && i < h.end {
				st = hlStyles[h.idx%len(hlStyles)]
				break
			}
		}
		if !hasStyle || st != segStyle {
			flushSeg()
			segStyle = st
			hasStyle = true
		}
		segBuf.WriteRune(r)
		used += w
	}
	endLine()
	return lines
}

func (m *Model) viewHelp(out []string) []string {
	lines := []string{
		" zlog 帮助 ",
		"",
		" 【查看页】",
		"   空格            跟随 ⇄ 暂停（暂停后画面定住，可翻页；再按恢复最新）",
		"   ↑ ↓ k j        上一行 / 下一行（自动进入暂停）",
		"   鼠标滚轮        上下翻看（跟随中向上滚自动暂停；Shift+拖动 可选中复制文本）",
		"   PgUp PgDn      向上翻一页 / 向下翻一页（翻到顶自动加载更早的日志）",
		"   Home            跳到已加载缓冲的最顶部",
		"   G / End         跳到最新并恢复跟随",
		"   /               筛选关键词：只显示同时包含这些词的行（类似 grep），not 排除",
		"                   例：error and timeout not debug",
		"   n / N           跳到下一个 / 上一个全文件命中，并显示命中序号与总数",
		"   f               筛选模式（默认） ⇄ 高亮模式（显示全部行，命中词着色）",
		"   c               清除筛选与高亮",
		"   t               按时间跳转：14:00 或 2026-12-31 14:00:00",
		"   b               返回日志列表",
		"   R               重载配置文件（新配置在重新打开日志后生效）",
		"   q               退出",
		"",
		" 【日志列表】",
		"   ↑ ↓             选择日志",
		"   Enter           打开",
		"   /               搜索日志（按名称或路径）",
		"   R               重载配置文件并重新扫描日志清单",
		"   q               退出",
		"",
		" 列表页每 2 秒自动扫描一次配置，新产生的日志文件会自动出现",
		" 按任意键关闭帮助",
	}
	for i := 0; i < len(out) && i < len(lines); i++ {
		if i == 0 {
			out[i] = titleStyle.Render(lines[i])
		} else {
			out[i] = lines[i]
		}
	}
	return out
}

// ---------- 按键处理 ----------

func (m *Model) handleKey(ev keyEvent) bool {
	if ev.kind == keyCtrlC {
		return true
	}
	if m.showHelp {
		m.showHelp = false
		return false
	}
	if m.inputMode != 0 {
		m.handleInputKey(ev)
		return false
	}
	if m.src == nil {
		return m.handleListKey(ev)
	}
	return m.handleLogKey(ev)
}

func (m *Model) handleInputKey(ev keyEvent) {
	switch ev.kind {
	case keyEsc:
		m.inputMode = 0
		m.input = ""
	case keyBackspace:
		m.input = trimLastRune(m.input)
	case keyEnter:
		in := strings.TrimSpace(m.input)
		mode := m.inputMode
		m.inputMode = 0
		m.input = ""
		if mode == 1 {
			if in == "" {
				m.expr = nil
				m.filterOnly = false
				m.resetSearch()
				m.setNotice("已清除筛选")
			} else {
				m.expr = ParseExpr(in)
				m.filterOnly = true // 默认过滤：只显示匹配行（类似 grep）
				m.setNotice("仅显示匹配行：" + in)
				m.startSearch()
			}
			return
		}
		if in == "" {
			return
		}
		t, ok := parseTimeInput(in, time.Now())
		if !ok {
			m.setNotice("时间格式无法识别：" + in)
			return
		}
		off, ok := m.src.findTime(t)
		if !ok {
			m.setNotice("该时间之后没有日志：" + t.Format("01-02 15:04:05"))
			return
		}
		m.src.loadFrom(off)
		m.follow = false
		m.unread = 0
		if len(m.src.ring) > 0 {
			m.topOff = m.src.ring[0].off
		} else {
			m.topOff = 0
		}
		m.setNotice("已定位到 " + t.Format("2006-01-02 15:04:05") + " 起")
	case keyRune:
		m.input += string(ev.r)
	}
}

func (m *Model) handleListKey(ev keyEvent) bool {
	items := m.listVisible()
	openSel := func() {
		if len(items) == 0 {
			return
		}
		if m.sel >= len(items) {
			m.sel = len(items) - 1
		}
		if m.sel < 0 {
			m.sel = 0
		}
		idx := items[m.sel]
		m.openEntry(&m.entries[idx])
	}
	page := m.height - 3
	if page < 1 {
		page = 1
	}

	if m.listSearching {
		switch ev.kind {
		case keyEsc:
			m.listSearching = false
			m.listSearch = ""
			m.sel = 0
		case keyEnter:
			m.listSearching = false
			openSel()
		case keyBackspace:
			m.listSearch = trimLastRune(m.listSearch)
			m.sel = 0
		case keyUp:
			if m.sel > 0 {
				m.sel--
			}
		case keyDown:
			if m.sel < len(items)-1 {
				m.sel++
			}
		case keyWheelUp:
			m.sel -= 3
			if m.sel < 0 {
				m.sel = 0
			}
		case keyWheelDown:
			m.sel += 3
			if m.sel > len(items)-1 {
				m.sel = len(items) - 1
			}
			if m.sel < 0 {
				m.sel = 0
			}
		case keyRune:
			m.listSearch += string(ev.r)
			m.sel = 0
		}
		return false
	}

	switch ev.kind {
	case keyWheelUp:
		m.sel -= 3
		if m.sel < 0 {
			m.sel = 0
		}
	case keyWheelDown:
		m.sel += 3
		if m.sel > len(items)-1 {
			m.sel = len(items) - 1
		}
		if m.sel < 0 {
			m.sel = 0
		}
	case keyUp:
		if m.sel > 0 {
			m.sel--
		}
	case keyDown:
		if m.sel < len(items)-1 {
			m.sel++
		}
	case keyPgUp:
		m.sel -= page
		if m.sel < 0 {
			m.sel = 0
		}
	case keyPgDown:
		m.sel += page
		if m.sel > len(items)-1 {
			m.sel = len(items) - 1
		}
		if m.sel < 0 {
			m.sel = 0
		}
	case keyEnter:
		openSel()
	case keyEsc:
		if m.listSearch != "" {
			m.listSearch = ""
			m.sel = 0
		}
	case keyRune:
		switch ev.r {
		case 'q':
			return true
		case 'k':
			if m.sel > 0 {
				m.sel--
			}
		case 'j':
			if m.sel < len(items)-1 {
				m.sel++
			}
		case '/':
			m.listSearching = true
			m.listSearch = ""
			m.sel = 0
		case 'R':
			m.reloadConfig()
		case '?':
			m.showHelp = true
		}
	}
	return false
}

// pageStep 翻页步长：上一帧实际显示的日志条数（长行折行后一屏条数会变少）。
func (m *Model) pageStep() int {
	if m.lastPageLogs > 0 {
		return m.lastPageLogs
	}
	return m.bodyHeight()
}

// resetSearch 取消并脱离当前搜索；旧扫描即使稍后退出，也无法再写入新搜索的状态。
func (m *Model) resetSearch() {
	if m.searchCancel != nil {
		close(m.searchCancel)
	}
	m.searchKey = ""
	m.searchHits = nil
	m.searchHitIdx = 0
	m.searchCurOff = -1
	m.searchRunning = false
	m.searchCancel = nil
	m.searchHitCh = nil
	m.searchDoneCh = nil
}

// startSearch 为当前表达式启动一次独立的全文件扫描。
func (m *Model) startSearch() {
	m.resetSearch()
	if m.src == nil || m.expr.Empty() {
		return
	}
	m.searchKey = m.expr.raw
	m.searchHits = make([]int64, 0, 64)
	m.searchCancel = make(chan struct{})
	m.searchHitCh, m.searchDoneCh = scanFileMatches(m.src.path, m.expr, m.searchCancel)
	m.searchRunning = true
	m.setNotice("正在全文件搜索…")
}

// finishSearch 收完结果通道中已产出的命中，再标记扫描完成。
func (m *Model) finishSearch() {
	for {
		select {
		case off := <-m.searchHitCh:
			m.searchHits = append(m.searchHits, off)
		default:
			m.searchRunning = false
			m.searchCancel = nil
			m.searchHitCh = nil
			m.searchDoneCh = nil
			return
		}
	}
}

// jumpSearchHit 跳到当前视口之后（或之前）的最近命中。
func (m *Model) jumpSearchHit(next bool) {
	if m.src == nil || m.expr.Empty() {
		m.setNotice("请先按 / 输入关键词")
		return
	}
	if m.searchKey != m.expr.raw || m.searchHits == nil {
		m.startSearch()
	}
	if len(m.searchHits) == 0 {
		if m.searchRunning {
			m.setNotice("正在全文件搜索…")
		} else {
			m.setNotice("没有更多命中")
		}
		return
	}

	// 已定位过命中时以「当前命中偏移」为基准，保证同一条记录内的多个命中也能逐个前进
	base := m.topOff
	if m.searchCurOff >= 0 {
		base = m.searchCurOff
	}
	idx := -1
	if next {
		pos := sort.Search(len(m.searchHits), func(i int) bool { return m.searchHits[i] > base })
		if pos < len(m.searchHits) {
			idx = pos
		}
	} else {
		pos := sort.Search(len(m.searchHits), func(i int) bool { return m.searchHits[i] >= base })
		if pos > 0 {
			idx = pos - 1
		}
	}
	if idx < 0 {
		m.setNotice("没有更多命中")
		return
	}

	hitOff := m.searchHits[idx]
	// multiline 下命中可能是堆栈续行：显示时回到该记录的首行，但基准仍按命中偏移推进
	viewOff := m.src.recordStartBefore(hitOff)
	m.src.loadFrom(viewOff)
	m.follow = false
	m.topOff = viewOff
	m.unread = 0
	m.searchCurOff = hitOff
	m.searchHitIdx = idx + 1
	if m.searchRunning {
		m.setNotice(fmt.Sprintf("命中 %d/%d（搜索中）", m.searchHitIdx, len(m.searchHits)))
	} else {
		m.setNotice(fmt.Sprintf("命中 %d/%d", m.searchHitIdx, len(m.searchHits)))
	}
}

func (m *Model) handleLogKey(ev keyEvent) bool {
	switch ev.kind {
	case keyWheelUp:
		m.scroll(-3)
	case keyWheelDown:
		m.scroll(3)
	case keyUp:
		m.scroll(-1)
	case keyDown:
		m.scroll(1)
	case keyPgUp:
		m.scroll(-m.pageStep())
	case keyPgDown:
		m.scroll(m.pageStep())
	case keyHome:
		m.scroll(-len(m.src.ring))
	case keyEnd:
		m.goBottom()
	case keyRune:
		switch ev.r {
		case ' ':
			if m.follow {
				m.pauseHere()
				m.setNotice("已暂停，可用 ↑↓ PgUp PgDn 翻页")
			} else {
				m.goBottom()
				m.setNotice("已恢复跟随")
			}
		case 'q':
			return true
		case 'G':
			m.goBottom()
		case 'k':
			m.scroll(-1)
		case 'j':
			m.scroll(1)
		case 'n':
			m.jumpSearchHit(true)
		case 'N':
			m.jumpSearchHit(false)
		case '/':
			m.inputMode = 1
			m.input = ""
			if m.expr != nil {
				m.input = m.expr.raw
			}
		case 't':
			m.inputMode = 2
			m.input = ""
		case 'f':
			if m.expr.Empty() {
				m.setNotice("请先按 / 输入筛选关键词，再按 f 切换")
			} else {
				m.filterOnly = !m.filterOnly
				if m.filterOnly {
					m.setNotice("筛选：只显示匹配行")
				} else {
					m.setNotice("高亮：显示全部行，命中词着色")
				}
			}
		case 'c':
			m.expr = nil
			m.filterOnly = false
			m.resetSearch()
			m.setNotice("已清除筛选")
		case 'b':
			m.backToList()
		case 'R':
			m.reloadConfig()
		case '?':
			m.showHelp = true
		}
	}
	return false
}

func (m *Model) openEntry(e *Entry) {
	m.resetSearch()
	if m.src != nil {
		m.src.Close()
	}
	m.cur = e
	m.src = OpenSource(e.Path, m.cfg, e.Multiline)
	m.follow = true
	m.topOff = 0
	m.unread = 0
	m.inputMode = 0
	m.input = ""
	m.notice = ""
	m.listSearching = false
	m.visKey = ""
	m.visVer = 0
	m.vis = nil
}

func (m *Model) backToList() {
	m.resetSearch()
	if m.src != nil {
		m.src.Close()
		m.src = nil
	}
	m.cur = nil
	m.follow = true
	m.unread = 0
	m.refreshEntries()
	m.sel = 0
	m.listSearch = ""
	m.listSearching = false
}

// ---------- 文本辅助 ----------

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1fG", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1fM", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fK", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%dB", n)
	}
}

// truncateToWidth 截断到不超过 w 显示列（超宽时以 … 结尾）。
func truncateToWidth(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if runewidth.StringWidth(s) <= w {
		return s
	}
	var b strings.Builder
	used := 0
	for _, r := range s {
		rw := runewidth.RuneWidth(r)
		if used+rw > w-1 {
			break
		}
		b.WriteRune(r)
		used += rw
	}
	b.WriteString("…")
	return b.String()
}

// fitWidth 截断或补空格到恰好 w 显示列。
func fitWidth(s string, w int) string {
	if w <= 0 {
		return ""
	}
	sw := runewidth.StringWidth(s)
	if sw > w {
		return truncateToWidth(s, w)
	}
	if sw < w {
		return s + strings.Repeat(" ", w-sw)
	}
	return s
}

// fitRight 截断或左补空格到恰好 w 显示列（右对齐）。
func fitRight(s string, w int) string {
	if w <= 0 {
		return ""
	}
	sw := runewidth.StringWidth(s)
	if sw > w {
		return truncateToWidth(s, w)
	}
	if sw < w {
		return strings.Repeat(" ", w-sw) + s
	}
	return s
}

func trimLastRune(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	return string(r[:len(r)-1])
}
