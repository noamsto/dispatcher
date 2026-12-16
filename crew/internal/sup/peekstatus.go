package sup

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// statusBar pins one line to the pane's last row: a scroll region keeps the
// view's lines above it, and every write redraws it. The size is read on each
// write, so a resize is picked up by the next line. All methods run under the
// view's write lock.
type statusBar struct {
	size  func() (rows, cols int)
	stage func() string
	color bool
	rows  int
}

// minBarRows is the smallest pane that still has room for text above the bar.
const minBarRows = 3

func (b *statusBar) dims() (rows, cols int, ok bool) {
	rows, cols = b.size()
	return rows, cols, rows >= minBarRows && cols > 0
}

// on sets the scroll region above the bar's row; the cursor lands at the
// region's top left.
func (b *statusBar) on() string {
	rows, _, ok := b.dims()
	if !ok {
		b.rows = 0
		return ""
	}
	b.rows = rows
	return fmt.Sprintf("\x1b[1;%dr", rows-1)
}

// bottom puts the cursor on the last row of the region.
func (b *statusBar) bottom() string {
	if b.rows == 0 {
		return ""
	}
	return fmt.Sprintf("\x1b[%d;1H", b.rows-1)
}

// off clears the bar and gives the whole screen back.
func (b *statusBar) off() string {
	if b.rows == 0 {
		return ""
	}
	r := b.rows
	b.rows = 0
	return fmt.Sprintf("\x1b[%d;1H\x1b[2K\x1b[r\x1b[%d;1H", r, r)
}

// fit re-applies the region when the pane was resized, keeping the cursor.
func (b *statusBar) fit() string {
	rows, _, ok := b.dims()
	if !ok || rows == b.rows {
		return ""
	}
	prev := b.rows
	b.rows = rows
	s := fmt.Sprintf("\x1b7\x1b[1;%dr\x1b8", rows-1)
	if prev != 0 && rows >= prev {
		return s
	}
	// The saved cursor may sit below the new region.
	return s + b.bottom()
}

// draw paints text on the bar's row and puts the cursor back.
func (b *statusBar) draw(text string) string {
	rows, cols, ok := b.dims()
	if !ok || b.rows == 0 {
		return ""
	}
	text = clipRunes(text, cols)
	if b.color {
		text = "\x1b[7m" + text + "\x1b[0m"
	}
	return fmt.Sprintf("\x1b7\x1b[%d;1H\x1b[2K%s\x1b8", rows, text)
}

// text is the bar's content: stage, time since the worker started, turn.
func (b *statusBar) text(elapsed time.Duration, turn int) string {
	stage := "-"
	if b.stage != nil {
		if s := b.stage(); s != "" {
			stage = peekClip(s)
		}
	}
	return " " + stage + " · " + peekClock(elapsed) + " · turn " + strconv.Itoa(turn)
}

// termSize is the size of the terminal on f, or 0 0.
func termSize(f *os.File) func() (int, int) {
	return func() (int, int) {
		ws, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
		if err != nil {
			return 0, 0
		}
		return int(ws.Row), int(ws.Col)
	}
}

const (
	stageTail  = 128 << 10
	stageEvery = 5 * time.Second
)

// busStage is the detail of the worker's latest `working` status row in the
// crew log, read at most every stageEvery.
func busStage(log, worker string) func() string {
	var mu sync.Mutex
	var at time.Time
	var last string
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(at) < stageEvery {
			return last
		}
		at = time.Now()
		if s := latestStage(log, worker); s != "" {
			last = s
		}
		return last
	}
}

func latestStage(log, worker string) string {
	f, err := os.Open(log)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return ""
	}
	off := max(fi.Size()-stageTail, 0)
	buf := make([]byte, fi.Size()-off)
	if _, err := f.ReadAt(buf, off); err != nil && err != io.EOF {
		return ""
	}
	return stageIn(buf, worker)
}

// stageIn scans log rows, newest first, for the worker's `working` detail.
func stageIn(buf []byte, worker string) string {
	lines := bytes.Split(buf, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		var row struct {
			From string `json:"from"`
			Kind string `json:"kind"`
			Body struct {
				State  string `json:"state"`
				Detail string `json:"detail"`
			} `json:"body"`
		}
		if json.Unmarshal(lines[i], &row) != nil || row.Kind != "status" || row.From != worker {
			continue
		}
		if row.Body.State == "working" && strings.TrimSpace(row.Body.Detail) != "" {
			return strings.TrimSpace(row.Body.Detail)
		}
	}
	return ""
}
