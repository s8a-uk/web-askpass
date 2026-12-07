package run

import (
	"bytes"
	"regexp"
	"strings"
)

// tailSize is how much raw output is kept for prompt detection.
const tailSize = 4096

// CSI, OSC (ended by BEL or ST), then any other ESC sequence.
var ansi = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|\x1b[ -/]*[0-~]")

// keepTail appends chunk to tail and keeps the last tailSize bytes.
func keepTail(tail, chunk []byte) []byte {
	tail = append(tail, chunk...)
	if n := len(tail) - tailSize; n > 0 {
		tail = append(tail[:0], tail[n:]...)
	}
	return tail
}

// stripANSI removes escape sequences. It runs on the whole tail, so sequences split across chunks are removed too.
func stripANSI(b []byte) []byte { return ansi.ReplaceAll(b, nil) }

// lastLine is the last line of text without surrounding spaces and control characters
// (it reaches the page, notifications and the log). Like Python's splitlines, CR also ends a line.
func lastLine(text string) string {
	text = strings.TrimRight(text, "\r\n")
	if i := strings.LastIndexAny(text, "\r\n"); i >= 0 {
		text = text[i+1:]
	}
	text = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return -1
		}
		return r
	}, text)
	return strings.TrimSpace(text)
}

// echoFilter removes, once, a value sent with echo on when the terminal shows it back.
// The value may arrive split across chunks, so a partial match at the end is held until the next chunk.
type echoFilter struct {
	value, hold []byte
}

// Flush returns the output held back for a possible match and stops expecting the value.
func (f *echoFilter) Flush() []byte {
	h := bytes.Clone(f.hold)
	f.Expect(nil)
	return h
}

// Expect takes ownership of value and zeroes it once it is removed or replaced.
func (f *echoFilter) Expect(value []byte) {
	clear(f.value)
	clear(f.hold) // may hold the start of the value
	f.value, f.hold = nil, nil
	if len(value) > 0 {
		f.value = value
	}
}

func (f *echoFilter) Feed(data []byte) []byte {
	if f.value == nil {
		return data
	}
	buf := append(f.hold, data...)
	f.hold = nil
	i, nl := bytes.Index(buf, f.value), bytes.IndexByte(buf, '\n')
	if nl >= 0 && (i < 0 || nl < i) { // the echo comes before the newline of the answer: it was not echoed
		f.Expect(nil)
		return buf
	}
	if i >= 0 {
		out := append(bytes.Clone(buf[:i]), buf[i+len(f.value):]...) // a copy: buf is zeroed next
		clear(buf)
		f.Expect(nil)
		return out
	}
	for k := min(len(f.value)-1, len(buf)); k > 0; k-- {
		if bytes.HasPrefix(f.value, buf[len(buf)-k:]) {
			f.hold = bytes.Clone(buf[len(buf)-k:])
			return buf[:len(buf)-k]
		}
	}
	return buf
}
