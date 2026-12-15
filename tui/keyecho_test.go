package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func TestKeyEchoOffByDefault(t *testing.T) {
	a := send(t, newTestApp(t), keyMsg("j"))
	view := stripANSI(a.View())
	if last := view[strings.LastIndex(view, "\n")+1:]; strings.HasPrefix(last, " keys") || a.height != 40 {
		t.Errorf("key echo shown without %s (height %d)", keyEchoEnv, a.height)
	}
}

func TestKeyEcho(t *testing.T) {
	a := newTestApp(t)
	a.keyEcho.on = true
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return now }
	a = send(t, a, tea.WindowSizeMsg{Width: 120, Height: 40})

	type1 := func(keys ...string) {
		for _, k := range keys {
			a = send(t, a, keyMsg(k))
			now = now.Add(100 * time.Millisecond)
		}
	}
	type1("G")
	for i := 0; i < 40; i++ {
		type1("k")
	}
	type1("z", "z", "z", "t", "g", "g", "down", "down")

	view := stripANSI(a.View())
	lines := strings.Split(view, "\n")
	if len(lines) != 40 {
		t.Fatalf("view is %d lines, want 40 (screen + key echo)", len(lines))
	}
	last := lines[len(lines)-1]
	for _, want := range []string{"keys", " G ", " k ×40 ", " zz ", " zt ", " gg ", " ↓ ×2 "} {
		if !strings.Contains(last, want) {
			t.Errorf("key echo %q lacks %q", last, want)
		}
	}
	if w := lipgloss.Width(last); w > 120 {
		t.Errorf("key echo is %d wide", w)
	}

	// After a pause the next key starts a fresh sequence.
	now = now.Add(keyEchoPause)
	type1("?")
	last = stripANSI(a.View())
	last = last[strings.LastIndex(last, "\n")+1:]
	if strings.Contains(last, "G") || !strings.Contains(last, " ? ") {
		t.Errorf("after a pause the echo is %q, want only ?", last)
	}
	// Overlays leave room for it too.
	if n := len(strings.Split(stripANSI(a.View()), "\n")); n != 40 {
		t.Errorf("help overlay + echo is %d lines, want 40", n)
	}
}
