package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// keyEchoEnv turns on the key echo: a line under the screen showing the keys
// just pressed, like a screencast tool, so a recording (the demo GIF) shows
// what drives it. Off by default.
const keyEchoEnv = "JIRA_TABBED_TUI_SHOW_KEYS"

const (
	keyEchoMax   = 8               // keys (or runs of one key) kept on the line
	keyEchoPause = 3 * time.Second // a pause this long starts a new sequence
)

var (
	keyEchoLabelStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#555555"))
	keyEchoKeyStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("#1e1e2e")).
				Background(lipgloss.Color("#b4befe")).Bold(true).Padding(0, 1)
	keyEchoOldStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#bac2de")).
			Background(lipgloss.Color("#45475a")).Padding(0, 1)
)

// keyRun is one key (or two-key vim motion such as zz), pressed n times in
// a row. prefix marks a g or z still waiting for the second key.
type keyRun struct {
	key    string
	n      int
	prefix bool
}

// keyEcho holds the recent keys shown by the key echo.
type keyEcho struct {
	on   bool
	runs []keyRun
	last time.Time
}

// add records a key pressed at now.
func (k keyEcho) add(key string, now time.Time) keyEcho {
	if !k.on {
		return k
	}
	runs := append([]keyRun(nil), k.runs...)
	if now.Sub(k.last) >= keyEchoPause {
		runs = nil
	}
	k.last = now
	n := len(runs)
	switch {
	case n > 0 && runs[n-1].prefix && completesMotion(runs[n-1].key, key):
		// The second key of gg / zz / zt / zb: one chip for the motion.
		motion := runs[n-1].key + key
		runs = runs[:n-1]
		if n > 1 && runs[n-2].key == motion && !runs[n-2].prefix {
			runs[n-2].n++
		} else {
			runs = append(runs, keyRun{key: motion, n: 1})
		}
	case key == "g" || key == "z":
		runs = append(runs, keyRun{key: key, n: 1, prefix: true})
	case n > 0 && runs[n-1].key == keyEchoName(key) && !runs[n-1].prefix:
		runs[n-1].n++
	default:
		runs = append(runs, keyRun{key: keyEchoName(key), n: 1})
	}
	if len(runs) > keyEchoMax {
		runs = runs[len(runs)-keyEchoMax:]
	}
	k.runs = runs
	return k
}

// keyEchoName is how a key reads on the echo line.
func keyEchoName(key string) string {
	switch key {
	case " ":
		return "space"
	case "up":
		return "↑"
	case "down":
		return "↓"
	case "left":
		return "←"
	case "right":
		return "→"
	}
	return key
}

// lines is how many screen lines the key echo takes.
func (k keyEcho) lines() int {
	if k.on {
		return 1
	}
	return 0
}

// view renders the echo line: the latest key highlighted, older ones dimmed,
// repeats counted ("k ×40").
func (k keyEcho) view(width int) string {
	parts := []string{keyEchoLabelStyle.Render(" keys")}
	for i, r := range k.runs {
		label := r.key
		if r.n > 1 {
			label = fmt.Sprintf("%s ×%d", r.key, r.n)
		}
		style := keyEchoOldStyle
		if i == len(k.runs)-1 {
			style = keyEchoKeyStyle
		}
		parts = append(parts, style.Render(label))
	}
	return lipgloss.NewStyle().MaxWidth(width).Render(strings.Join(parts, " "))
}
