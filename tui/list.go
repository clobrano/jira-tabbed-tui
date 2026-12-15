package tui

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/table"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/clobrano/jira-tabbed-tui/config"
	"github.com/clobrano/jira-tabbed-tui/model"
	"github.com/sahilm/fuzzy"
)

var (
	tableBaseStyle = lipgloss.NewStyle().
			BorderStyle(lipgloss.NormalBorder()).
			BorderForeground(lipgloss.Color("#444444"))

	staleStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#ffaa00")).
			Italic(true)

	errorListStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#ff4444")).
			Padding(1, 2)

	loadMoreStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#888888")).
			Italic(true).
			Padding(0, 2)

	filterBarActiveStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("#5555ff")).
				Bold(true)

	filterBarAppliedStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("#aaaaff"))

	filterHintStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#555555")).
			Italic(true)
)

// columnDefaultWidths holds the default width for each known list field.
// Width 0 means the column is flexible (expands to fill remaining space).
var columnDefaultWidths = map[string]int{
	"key":      12,
	"type":     10,
	"summary":  0, // flexible
	"priority": 10,
	"status":   12,
	"duedate":  12,
	"assignee": 20,
	"created":  12,
	"updated":  12,
}

// columnDefaultLabels holds the header label for each known list field.
var columnDefaultLabels = map[string]string{
	"key":      "Key",
	"type":     "Type",
	"summary":  "Summary",
	"priority": "Priority",
	"status":   "Status",
	"duedate":  "Due Date",
	"assignee": "Assignee",
	"created":  "Created",
	"updated":  "Updated",
}

// IssueList renders a configurable-column issue table for a single tab.
type IssueList struct {
	columns      []config.ListColumn
	allIssues    []model.Issue // full unfiltered set (in current sort order)
	issues       []model.Issue // currently displayed (filtered or all)
	filterActive bool
	filterQuery  string
	filterInput  textinput.Model
	sortField    string // "" = server order
	sortAsc      bool
	total        int
	loading      bool
	loadingMore  bool // more pages are loading in the background
	capped       bool // stopped at list.max_issues; more exist in Jira
	truncated    bool // jira-cli fallback: a full page, more may exist
	err          error
	stale        bool
	cursor       int
	offset       int // first row shown; kept so the cursor stays in view
	width        int
	height       int
	spinner      spinner.Model
	tbl          table.Model
}

func NewIssueList(columns []config.ListColumn) IssueList {
	s := spinner.New()
	s.Spinner = spinner.Dot
	s.Style = lipgloss.NewStyle().Foreground(lipgloss.Color("#5555ff"))
	ti := textinput.New()
	ti.Placeholder = "fuzzy filter…"
	ti.CharLimit = 128
	return IssueList{columns: columns, spinner: s, loading: true, filterInput: ti}
}

func (l IssueList) SetSize(w, h int) IssueList {
	l.width = w
	l.height = h
	l = l.refresh()
	return l
}

func (l IssueList) SetIssues(issues []model.Issue, total int, stale bool, err error) IssueList {
	// The cursor stays on the same issue (and on the same screen row) when it
	// is still in the new list, e.g. after a refresh.
	selected, hadSelection := l.SelectedIssue()
	l.total = total
	l.stale = stale
	l.err = err
	l.loading = false
	l.loadingMore = false
	// Re-apply current sort to fresh data.
	if l.sortField != "" {
		l.allIssues = sortIssues(issues, l.sortField, l.sortAsc)
	} else {
		l.allIssues = issues
	}
	if l.filterQuery != "" {
		l.issues = applyFuzzyFilter(l.filterQuery, l.allIssues)
	} else {
		l.issues = l.allIssues
	}
	if hadSelection {
		for i, iss := range l.issues {
			if iss.Key == selected.Key {
				l.offset += i - l.cursor
				l.cursor = i
				break
			}
		}
	}
	if l.cursor >= len(l.issues) && len(l.issues) > 0 {
		l.cursor = len(l.issues) - 1
	}
	l = l.refresh()
	return l
}

// SetSort applies an in-memory sort without fetching new data.
func (l IssueList) SetSort(field string, asc bool) IssueList {
	l.sortField = field
	l.sortAsc = asc
	if field != "" {
		l.allIssues = sortIssues(l.allIssues, field, asc)
	}
	if l.filterQuery != "" {
		l.issues = applyFuzzyFilter(l.filterQuery, l.allIssues)
	} else {
		l.issues = l.allIssues
	}
	l.cursor = 0
	l = l.refresh()
	return l
}

func (l IssueList) SortField() string { return l.sortField }
func (l IssueList) SortAsc() bool     { return l.sortAsc }

func (l IssueList) SetLoading(v bool) IssueList {
	l.loading = v
	l = l.refresh()
	return l
}

// SetPaging records how the loaded rows relate to the full result: more
// pages still loading, stopped at the max_issues cap, or a full jira-cli
// page that may be missing the rest.
func (l IssueList) SetPaging(loadingMore, capped, truncated bool) IssueList {
	l.loadingMore, l.capped, l.truncated = loadingMore, capped, truncated
	return l
}

func (l IssueList) MoveUp() IssueList {
	if l.cursor > 0 {
		l.cursor--
		l = l.refresh()
	}
	return l
}

func (l IssueList) MoveDown() IssueList {
	if l.cursor < len(l.issues)-1 {
		l.cursor++
		l = l.refresh()
	}
	return l
}

// MoveTop moves the cursor to the first row.
func (l IssueList) MoveTop() IssueList {
	if len(l.issues) > 0 {
		l.cursor = 0
		l = l.refresh()
	}
	return l
}

// MoveBottom moves the cursor to the last loaded row.
func (l IssueList) MoveBottom() IssueList {
	if len(l.issues) > 0 {
		l.cursor = len(l.issues) - 1
		l = l.refresh()
	}
	return l
}

// ScrollCursorTo scrolls, without moving the cursor, so the cursor row sits
// in the middle ("center"), at the "top" or at the "bottom" of the visible
// rows (vim's zz / zt / zb), keeping scrollMargin rows of context.
func (l IssueList) ScrollCursorTo(where string) IssueList {
	vis := l.visibleRows()
	margin := min(scrollMargin, (vis-1)/2)
	switch where {
	case "center":
		l.offset = l.cursor - (vis-1)/2
	case "top":
		l.offset = l.cursor - margin
	case "bottom":
		l.offset = l.cursor + margin - vis + 1
	}
	return l.refresh()
}

// scrollMargin is how many rows of context stay visible above and below the
// cursor while scrolling (like vim's scrolloff).
const scrollMargin = 2

// tableHeight is the height handed to the table. The table subtracts its
// header row when it is created (before our styles add the header's
// underline), so it shows tableHeight-1 rows.
func (l IssueList) tableHeight() int {
	h := l.height - 4
	if l.filterActive || l.filterQuery != "" {
		h--
	}
	if h < 3 {
		h = 3
	}
	return h
}

// visibleRows is how many issue rows fit in the table.
func (l IssueList) visibleRows() int { return l.tableHeight() - 1 }

// refresh scrolls so the cursor is in view, with scrollMargin rows of
// context where possible, and rebuilds the table for the visible rows.
func (l IssueList) refresh() IssueList {
	n, vis := len(l.issues), l.visibleRows()
	margin := min(scrollMargin, (vis-1)/2)
	if l.cursor-margin < l.offset {
		l.offset = l.cursor - margin
	}
	if l.cursor+margin > l.offset+vis-1 {
		l.offset = l.cursor + margin - vis + 1
	}
	l.offset = max(0, min(l.offset, n-vis))
	l.tbl = l.buildTable()
	return l
}

func (l IssueList) Cursor() int { return l.cursor }

func (l IssueList) SelectedIssue() (model.Issue, bool) {
	if l.cursor < 0 || l.cursor >= len(l.issues) {
		return model.Issue{}, false
	}
	return l.issues[l.cursor], true
}

// AtBottom returns true when the cursor is at the last item.
func (l IssueList) AtBottom() bool {
	return len(l.issues) > 0 && l.cursor == len(l.issues)-1
}

// IsFilterActive reports whether the filter input bar is visible.
func (l IssueList) IsFilterActive() bool { return l.filterActive }

// IsFilterApplied reports whether a filter query is currently narrowing results.
func (l IssueList) IsFilterApplied() bool { return l.filterQuery != "" }

// ActivateFilter opens the filter input bar.
func (l IssueList) ActivateFilter() IssueList {
	l.filterActive = true
	l.filterInput.Focus()
	l.filterInput.SetValue(l.filterQuery)
	l.filterInput.CursorEnd()
	l = l.refresh()
	return l
}

// DeactivateFilter closes the filter bar while keeping the filter applied.
func (l IssueList) DeactivateFilter() IssueList {
	l.filterActive = false
	l.filterInput.Blur()
	l = l.refresh()
	return l
}

// ClearFilter removes the filter and restores the full issue list.
func (l IssueList) ClearFilter() IssueList {
	l.filterActive = false
	l.filterQuery = ""
	l.filterInput.SetValue("")
	l.filterInput.Blur()
	l.issues = l.allIssues
	l.cursor = 0
	l = l.refresh()
	return l
}

// UpdateFilter forwards a key/msg to the filter input and re-applies fuzzy filtering.
func (l IssueList) UpdateFilter(msg tea.Msg) (IssueList, tea.Cmd) {
	var cmd tea.Cmd
	l.filterInput, cmd = l.filterInput.Update(msg)
	l.filterQuery = l.filterInput.Value()
	if l.filterQuery != "" {
		l.issues = applyFuzzyFilter(l.filterQuery, l.allIssues)
	} else {
		l.issues = l.allIssues
	}
	l.cursor = 0
	l = l.refresh()
	return l, cmd
}

func (l IssueList) SpinnerTick() (IssueList, tea.Cmd) {
	var cmd tea.Cmd
	l.spinner, cmd = l.spinner.Update(l.spinner.Tick())
	return l, cmd
}

func (l IssueList) Init() tea.Cmd {
	return l.spinner.Tick
}

// colWidth returns the effective pixel width for a configured column.
// Width==0 in config means "use the field default" (0 = flexible for summary).
func colWidth(c config.ListColumn) int {
	if c.Width > 0 {
		return c.Width
	}
	if w, ok := columnDefaultWidths[c.Field]; ok {
		return w
	}
	return 10
}

// colLabel returns the header label for a configured column.
func colLabel(c config.ListColumn) string {
	if c.Label != "" {
		return c.Label
	}
	if l, ok := columnDefaultLabels[c.Field]; ok {
		return l
	}
	return c.Field
}

// issueFieldValue extracts the value for a field ID from an Issue.
func issueFieldValue(iss model.Issue, field string) string {
	switch field {
	case "key":
		return iss.Key
	case "type":
		return iss.Type
	case "summary":
		return iss.Summary
	case "priority":
		return iss.Priority
	case "status":
		return iss.Status
	case "duedate":
		return iss.DueDate
	case "assignee":
		return iss.Assignee
	case "created":
		return iss.Created
	case "updated":
		return iss.Updated
	}
	if val, ok := iss.Fields[field]; ok {
		return formatFieldValue(val)
	}
	return ""
}

// sortIssues returns a sorted copy of issues; original slice is not modified.
func sortIssues(issues []model.Issue, field string, asc bool) []model.Issue {
	if field == "" || len(issues) == 0 {
		return issues
	}
	sorted := make([]model.Issue, len(issues))
	copy(sorted, issues)
	sort.SliceStable(sorted, func(i, j int) bool {
		var less bool
		if field == "key" {
			less = issueKeyLess(sorted[i].Key, sorted[j].Key)
		} else {
			vi := strings.ToLower(issueFieldValue(sorted[i], field))
			vj := strings.ToLower(issueFieldValue(sorted[j], field))
			less = vi < vj
		}
		if asc {
			return less
		}
		return !less
	})
	return sorted
}

// issueKeyLess compares two Jira keys (e.g. PROJ-10 < PROJ-20) numerically.
func issueKeyLess(a, b string) bool {
	ai := strings.LastIndex(a, "-")
	bi := strings.LastIndex(b, "-")
	if ai < 0 || bi < 0 {
		return a < b
	}
	aPrefix, bPrefix := a[:ai], b[:bi]
	if aPrefix != bPrefix {
		return aPrefix < bPrefix
	}
	an, aerr := strconv.Atoi(a[ai+1:])
	bn, berr := strconv.Atoi(b[bi+1:])
	if aerr != nil || berr != nil {
		return a[ai+1:] < b[bi+1:]
	}
	return an < bn
}

// Columns returns the columns the list displays.
func (l IssueList) Columns() []config.ListColumn {
	if len(l.columns) == 0 {
		return []config.ListColumn{
			{Field: "key"}, {Field: "type"}, {Field: "summary"}, {Field: "status"},
		}
	}
	return l.columns
}

func (l IssueList) buildTable() table.Model {
	if l.width == 0 {
		return table.Model{}
	}

	columns := l.Columns()

	// Find the flexible column index (effective width == 0).
	flexIdx := -1
	for i, c := range columns {
		if colWidth(c) == 0 {
			flexIdx = i
			break
		}
	}
	// If none explicitly flexible, make the last column flexible.
	if flexIdx == -1 {
		flexIdx = len(columns) - 1
	}

	// Each column gains 2 chars from cell Padding(0,1); outer NormalBorder adds 2.
	borders := len(columns)*2 + 2
	fixedW := 0
	for i, c := range columns {
		if i != flexIdx {
			fixedW += colWidth(c)
		}
	}
	flexW := l.width - fixedW - borders
	if flexW < 10 {
		flexW = 10
	}

	cols := make([]table.Column, len(columns))
	for i, c := range columns {
		w := colWidth(c)
		if i == flexIdx {
			w = flexW
		}
		title := colLabel(c)
		if l.sortField == c.Field {
			if l.sortAsc {
				title += " ▲"
			} else {
				title += " ▼"
			}
		}
		cols[i] = table.Column{Title: title, Width: w}
	}

	// Only the visible window goes to the table: it then never scrolls on its
	// own, and the cursor row is always on screen.
	end := min(l.offset+l.visibleRows(), len(l.issues))
	window := l.issues[min(l.offset, end):end]
	rows := make([]table.Row, 0, len(window))
	for _, iss := range window {
		row := make(table.Row, len(columns))
		for i, c := range columns {
			v := issueFieldValue(iss, c.Field)
			maxW := cols[i].Width - 2
			if maxW > 0 && len(v) > maxW {
				v = v[:maxW-1] + "…"
			}
			row[i] = v
		}
		rows = append(rows, row)
	}

	t := table.New(
		table.WithColumns(cols),
		table.WithRows(rows),
		table.WithFocused(true),
		table.WithHeight(l.tableHeight()),
	)
	ts := table.DefaultStyles()
	ts.Header = ts.Header.
		BorderStyle(lipgloss.NormalBorder()).
		BorderForeground(lipgloss.Color("#444444")).
		BorderBottom(true).
		Bold(true).
		Foreground(lipgloss.Color("#cccccc"))
	ts.Selected = ts.Selected.
		Foreground(lipgloss.Color("#ffffff")).
		Background(lipgloss.Color("#3333aa")).
		Bold(true)
	t.SetStyles(ts)
	if c := l.cursor - l.offset; c >= 0 && c < len(rows) {
		t.SetCursor(c)
	}
	return t
}

func (l IssueList) View() string {
	if l.loading {
		return fmt.Sprintf("\n  %s Loading…", l.spinner.View())
	}

	var sb strings.Builder

	if l.err != nil && l.stale {
		sb.WriteString(staleStyle.Render("  ⚠ Possibly out of date — last fetch failed: " + l.err.Error()))
		sb.WriteString("\n")
	} else if l.err != nil {
		return errorListStyle.Render("Error: " + MapCLIError(l.err.Error()))
	}

	if len(l.issues) == 0 {
		if l.filterQuery != "" {
			sb.WriteString(statusIdleStyle.Padding(1, 2).Render(
				fmt.Sprintf("No matches for %q.", l.filterQuery)))
		} else {
			sb.WriteString(statusIdleStyle.Padding(1, 2).Render("No issues found."))
		}
		sb.WriteString(l.filterBarView())
		return sb.String()
	}

	sb.WriteString(tableBaseStyle.Render(l.tbl.View()))

	sb.WriteString("\n" + loadMoreStyle.Render("  "+l.positionLine()))

	sb.WriteString(l.filterBarView())

	return sb.String()
}

// positionLine says where the cursor is, what lies outside the visible rows
// and how loading is going, e.g. "row 31 of 300 · ↑ 20 above · ↓ 249 below ·
// loading 300 of 480…".
func (l IssueList) positionLine() string {
	n := len(l.issues)
	parts := []string{fmt.Sprintf("row %d of %d", l.cursor+1, n)}
	if l.offset > 0 {
		parts = append(parts, fmt.Sprintf("↑ %d above", l.offset))
	}
	if below := n - (l.offset + l.visibleRows()); below > 0 {
		parts = append(parts, fmt.Sprintf("↓ %d below", below))
	}
	loaded := len(l.allIssues)
	switch {
	case l.loadingMore && l.total > loaded:
		parts = append(parts, fmt.Sprintf("loading %d of %d…", loaded, l.total))
	case l.loadingMore:
		parts = append(parts, fmt.Sprintf("loading %d…", loaded))
	case l.capped && l.total > loaded:
		parts = append(parts, fmt.Sprintf("showing first %d of %d — narrow the JQL to see the rest", loaded, l.total))
	case l.capped:
		parts = append(parts, fmt.Sprintf("showing first %d — narrow the JQL to see the rest", loaded))
	case l.truncated:
		parts = append(parts, fmt.Sprintf("first %d shown — set JIRA_API_TOKEN to load them all", loaded))
	}
	return strings.Join(parts, " · ")
}

func (l IssueList) filterBarView() string {
	if l.filterActive {
		hint := filterHintStyle.Render("  Enter to apply · Esc to clear")
		return "\n" + filterBarActiveStyle.Render("/") + " " + l.filterInput.View() + hint
	}
	if l.filterQuery != "" {
		count := fmt.Sprintf("(%d of %d)", len(l.issues), len(l.allIssues))
		hint := filterHintStyle.Render(fmt.Sprintf("  %s  / to re-edit · Esc to clear", count))
		return "\n" + filterBarAppliedStyle.Render("filter: "+l.filterQuery) + hint
	}
	return ""
}

// applyFuzzyFilter filters issues using fuzzy matching across all visible fields.
func applyFuzzyFilter(pattern string, issues []model.Issue) []model.Issue {
	if pattern == "" || len(issues) == 0 {
		return issues
	}
	targets := make([]string, len(issues))
	for i, iss := range issues {
		targets[i] = strings.Join(
			[]string{iss.Key, iss.Type, iss.Summary, iss.Priority, iss.Status, iss.DueDate}, " ")
	}
	matches := fuzzy.Find(pattern, targets)
	result := make([]model.Issue, 0, len(matches))
	for _, m := range matches {
		result = append(result, issues[m.Index])
	}
	return result
}
