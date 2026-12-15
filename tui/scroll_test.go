package tui

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/clobrano/jira-tabbed-tui/backend"
	"github.com/clobrano/jira-tabbed-tui/model"
)

func longListApp(t *testing.T, n, total int) App {
	t.Helper()
	a := newTestApp(t)
	a = send(t, a, tea.WindowSizeMsg{Width: 120, Height: 30})
	issues := make([]model.Issue, n)
	for i := range issues {
		issues[i] = model.Issue{Key: fmt.Sprintf("P-%d", i+1), Summary: "s", Status: "To Do"}
	}
	return send(t, a, backend.ListFetchedMsg{TabIdx: 1, Gen: a.tabs[1].loadGen, Issues: issues, Total: total})
}

func selectedKey(a App) string {
	iss, _ := a.tabs[a.activeTab].list.SelectedIssue()
	return iss.Key
}

// keyOnScreen reports whether an issue key is rendered as a whole word.
func keyOnScreen(screen, key string) bool {
	return regexp.MustCompile(`\b` + regexp.QuoteMeta(key) + `\b`).MatchString(screen)
}

func TestCursorStaysOnScreenInLongList(t *testing.T) {
	a := longListApp(t, 50, 50)
	for i := 0; i < 49; i++ {
		a = send(t, a, keyMsg("j"))
		screen := stripANSI(a.View())
		if !keyOnScreen(screen, selectedKey(a)) {
			t.Fatalf("after %d× j, selected %s is not on screen:\n%s", i+1, selectedKey(a), screen)
		}
		if h := lipgloss.Height(screen); h > 30 {
			t.Fatalf("screen is %d rows, terminal has 30", h)
		}
	}
	// And all the way back up.
	for i := 0; i < 49; i++ {
		a = send(t, a, keyMsg("k"))
		if screen := stripANSI(a.View()); !keyOnScreen(screen, selectedKey(a)) {
			t.Fatalf("after %d× k, selected %s is not on screen", i+1, selectedKey(a))
		}
	}
}

func TestPositionLineCountsRowsOutOfView(t *testing.T) {
	a := longListApp(t, 50, 120)
	l := a.tabs[1].list
	vis := l.visibleRows()

	if got := l.positionLine(); got != fmt.Sprintf("row 1 of 50 · ↓ %d below", 50-vis) {
		t.Errorf("top: %q", got)
	}

	// Scrolling keeps scrollMargin rows of context below the cursor.
	for i := 0; i < 30; i++ {
		a = send(t, a, keyMsg("j"))
	}
	l = a.tabs[1].list
	above := 30 + scrollMargin - vis + 1
	want := fmt.Sprintf("row 31 of 50 · ↑ %d above · ↓ %d below", above, 50-above-vis)
	if got := l.positionLine(); !strings.HasPrefix(got, want) {
		t.Errorf("middle: %q, want prefix %q", got, want)
	}

	// Moving back up inside the window doesn't scroll.
	a = send(t, a, keyMsg("k"))
	if got := a.tabs[1].list.offset; got != above {
		t.Errorf("k inside the window scrolled: offset %d, want %d", got, above)
	}

	a = send(t, a, keyMsg("G"))
	if got := a.tabs[1].list.positionLine(); got != fmt.Sprintf("row 50 of 50 · ↑ %d above", 50-vis) {
		t.Errorf("bottom: %q", got)
	}
	if !strings.Contains(stripANSI(a.View()), "row 50 of 50") {
		t.Error("position line not rendered")
	}
}

// zz / zt / zb scroll the cursor row to the middle / top / bottom of the
// visible rows without moving the cursor.
func TestScrollCursorZMotions(t *testing.T) {
	a := longListApp(t, 50, 50)
	for i := 0; i < 20; i++ {
		a = send(t, a, keyMsg("j"))
	}
	l := a.tabs[1].list
	vis := l.visibleRows()
	row := func(a App) int { l := a.tabs[1].list; return l.cursor - l.offset }

	for _, tc := range []struct {
		keys string
		want int
	}{
		{"zt", scrollMargin},
		{"zb", vis - 1 - scrollMargin},
		{"zz", (vis - 1) / 2},
	} {
		a = send(t, a, keyMsg(tc.keys[:1]), keyMsg(tc.keys[1:]))
		if selectedKey(a) != "P-21" {
			t.Fatalf("%s moved the cursor to %s", tc.keys, selectedKey(a))
		}
		if got := row(a); got != tc.want {
			t.Errorf("%s: cursor on screen row %d, want %d", tc.keys, got, tc.want)
		}
		if !keyOnScreen(stripANSI(a.View()), "P-21") {
			t.Errorf("%s: P-21 is not on screen", tc.keys)
		}
	}

	// Near the top there is nothing above to scroll in: the list stays put.
	a = send(t, a, keyMsg("g"), keyMsg("g"), keyMsg("j"), keyMsg("z"), keyMsg("b"))
	if l := a.tabs[1].list; l.offset != 0 || selectedKey(a) != "P-2" {
		t.Errorf("zb near the top: offset %d, cursor %s", l.offset, selectedKey(a))
	}

	// z followed by another key cancels the motion; that key still works.
	a = send(t, a, keyMsg("z"), keyMsg("j"))
	if selectedKey(a) != "P-3" || a.pendingPrefix != "" {
		t.Errorf("z j: cursor %s, pending %q", selectedKey(a), a.pendingPrefix)
	}
	// g z is not a motion either: z starts a new one.
	a = send(t, a, keyMsg("g"), keyMsg("z"))
	if a.pendingPrefix != "z" || selectedKey(a) != "P-3" {
		t.Errorf("g z: cursor %s, pending %q", selectedKey(a), a.pendingPrefix)
	}
}
