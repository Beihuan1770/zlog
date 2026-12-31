package main

import (
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// style 是最小化的 ANSI 256 色样式（不查询终端，不会阻塞）。
type style struct {
	fg   string
	bg   string
	bold bool
}

func (s style) Bold(v bool) style {
	s.bold = v
	return s
}

func (s style) Render(text string) string {
	if text == "" {
		return ""
	}
	if s.fg == "" && s.bg == "" && !s.bold {
		return text
	}
	var b strings.Builder
	b.WriteString("[0")
	if s.bold {
		b.WriteString(";1")
	}
	if s.fg != "" {
		b.WriteString(";38;5;")
		b.WriteString(s.fg)
	}
	if s.bg != "" {
		b.WriteString(";48;5;")
		b.WriteString(s.bg)
	}
	b.WriteString("m")
	b.WriteString(text)
	b.WriteString("[0m")
	return b.String()
}

type keyKind int

const (
	keyRune keyKind = iota
	keyUp
	keyDown
	keyLeft
	keyRight
	keyPgUp
	keyPgDown
	keyHome
	keyEnd
	keyEnter
	keyEsc
	keyBackspace
	keyCtrlC
	keyWheelUp
	keyWheelDown
)

type keyEvent struct {
	kind keyKind
	r    rune
}

// readKeys 持续读取标准输入并解析按键事件。
func readKeys(fd int, out chan<- keyEvent) {
	buf := make([]byte, 128)
	for {
		n, err := unix.Read(fd, buf)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			return
		}
		if n <= 0 {
			return
		}
		chunk := append([]byte(nil), buf[:n]...)

		// ESC 开头的序列可能被拆成多次读取，短暂等待补全后续字节
		if chunk[0] == 0x1b && n == 1 {
			more := make([]byte, 64)
			for {
				r, err := selectRead(fd, more, 20)
				if err != nil || r <= 0 {
					break
				}
				chunk = append(chunk, more[:r]...)
				if len(chunk) >= 8 {
					break
				}
			}
		}

		for _, ev := range parseKeys(chunk) {
			out <- ev
		}
	}
}

// selectRead 在 timeoutMs 内等待可读后再读取。
func selectRead(fd int, buf []byte, timeoutMs int) (int, error) {
	var fds unix.FdSet
	fds.Set(fd)
	tv := unix.NsecToTimeval(int64(timeoutMs) * int64(time.Millisecond))
	n, err := unix.Select(fd+1, &fds, nil, nil, &tv)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, nil
	}
	return unix.Read(fd, buf)
}

func isCSIFinal(b byte) bool {
	return b >= 0x40 && b <= 0x7e
}

func mapSeq(seq string) (keyEvent, bool) {
	// SGR 鼠标序列：ESC [ < 按钮 ; 列 ; 行 M/m，滚轮上 64、滚轮下 65
	if strings.HasPrefix(seq, "\x1b[<") && (strings.HasSuffix(seq, "M") || strings.HasSuffix(seq, "m")) {
		body := seq[3 : len(seq)-1]
		if i := strings.IndexByte(body, ';'); i >= 0 {
			body = body[:i]
		}
		switch body {
		case "64":
			return keyEvent{kind: keyWheelUp}, true
		case "65":
			return keyEvent{kind: keyWheelDown}, true
		}
		return keyEvent{}, false
	}
	switch seq {
	case "\x1b[A", "\x1bOA":
		return keyEvent{kind: keyUp}, true
	case "\x1b[B", "\x1bOB":
		return keyEvent{kind: keyDown}, true
	case "\x1b[D", "\x1bOD":
		return keyEvent{kind: keyLeft}, true
	case "\x1b[C", "\x1bOC":
		return keyEvent{kind: keyRight}, true
	case "\x1b[5~":
		return keyEvent{kind: keyPgUp}, true
	case "\x1b[6~":
		return keyEvent{kind: keyPgDown}, true
	case "\x1b[H", "\x1b[1~", "\x1bOH", "\x1b[7~":
		return keyEvent{kind: keyHome}, true
	case "\x1b[F", "\x1b[4~", "\x1bOF", "\x1b[8~":
		return keyEvent{kind: keyEnd}, true
	}
	return keyEvent{}, false
}

// parseKeys 解析一次读取到的字节为按键事件。
func parseKeys(data []byte) []keyEvent {
	var out []keyEvent
	i := 0
	for i < len(data) {
		b := data[i]
		switch {
		case b == 0x1b:
			rest := data[i:]
			// X10 鼠标序列：ESC [ M 按钮 列 行（老终端不带 SGR 时）
			if len(rest) >= 3 && rest[1] == '[' && rest[2] == 'M' {
				if len(rest) >= 6 {
					btn := int(rest[3]) - 32
					i += 6
					switch btn {
					case 64:
						out = append(out, keyEvent{kind: keyWheelUp})
					case 65:
						out = append(out, keyEvent{kind: keyWheelDown})
					}
					continue
				}
				i = len(data)
				continue
			}
			if len(rest) >= 2 && (rest[1] == '[' || rest[1] == 'O') {
				end := 2
				for end < len(rest) && !isCSIFinal(rest[end]) {
					end++
				}
				if end < len(rest) {
					if ev, ok := mapSeq(string(rest[:end+1])); ok {
						out = append(out, ev)
					}
					i += end + 1
					continue
				}
				// 不完整序列，丢弃
				i = len(data)
				continue
			}
			out = append(out, keyEvent{kind: keyEsc})
			i++
		case b == 0x03:
			out = append(out, keyEvent{kind: keyCtrlC})
			i++
		case b == '\r' || b == '\n':
			out = append(out, keyEvent{kind: keyEnter})
			i++
		case b == 0x7f || b == 0x08:
			out = append(out, keyEvent{kind: keyBackspace})
			i++
		case b >= 0x20:
			r, size := utf8.DecodeRune(data[i:])
			if r == utf8.RuneError && size <= 1 {
				i++
				continue
			}
			out = append(out, keyEvent{kind: keyRune, r: r})
			i += size
		default:
			i++
		}
	}
	return out
}
