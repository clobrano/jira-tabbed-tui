package tui

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/clobrano/jira-tabbed-tui/backend"
	"github.com/clobrano/jira-tabbed-tui/config"
	"github.com/clobrano/jira-tabbed-tui/model"
	"github.com/clobrano/jira-tabbed-tui/tui/actions"
)

type viewMode int

const (
	viewList   viewMode = iota
	viewDetail viewMode = iota
)

type overlayMode int

const (
	overlayNone          overlayMode = iota
	overlayTransition    overlayMode = iota
	overlayLabels        overlayMode = iota
	overlayComment       overlayMode = iota
	overlayHelp          overlayMode = iota
	overlayFields        overlayMode = iota
	overlayFieldsConfirm overlayMode = iota
	overlayAddTab        overlayMode = iota
	overlayConfirmDelete overlayMode = iota
	overlayEditJQL       overlayMode = iota
	overlaySort          overlayMode = iota
	overlayAssign        overlayMode = iota
	overlayOptionPicker  overlayMode = iota
	overlayFieldText     overlayMode = iota
	overlayCopy          overlayMode = iota
)

// tabState holds per-tab runtime state.
type tabState struct {
	name   string
	jql    string
	list   IssueList
	// loadGen identifies this tab's current load (unique across tabs, see
	// App.loadSeq); pages of a superseded load (after a refresh, a JQL
	// change or a tab removal) are ignored.
	loadGen int
	// fetchedAt is when the shown issues came from Jira; refreshFailed marks
	// a failed refresh that left older (or no) data on screen.
	fetchedAt     time.Time
	refreshFailed bool
	// refreshing marks a background refresh: the rows on screen stay until
	// the new list is complete (refreshLoaded of refreshTotal so far).
	refreshing    bool
	refreshLoaded int
	refreshTotal  int
	// triedAt is when the last load or refresh started, so a failing one is
	// not retried on every auto-refresh tick.
	triedAt time.Time
	// Search tab only
	search   SearchInput
	isSearch bool
}

// pendingViewState is a history entry's saved view, applied when its issue loads.
type pendingViewState struct {
	key  string
	view DetailViewState
}

// FieldsOverlayMsg is sent to open the field-discovery overlay.
type FieldsOverlayMsg struct {
	Fields []model.Field
}

// browserOpenDoneMsg is sent after the "open in browser" action.
// Kept separate from WriteActionDoneMsg so it does not trigger a cache refetch.
type browserOpenDoneMsg struct {
	err error
}

// App is the root Bubbletea model.
type App struct {
	keyEcho      keyEcho // screencast-style line of the keys just pressed (off by default)
	cfg          config.Config
	configPath   string
	runner       backend.Runner
	cache        *backend.Cache
	tabs         []tabState
	loadSeq      int // last tabState.loadGen handed out
	activeTab    int
	view         viewMode
	overlay      overlayMode
	detail       Detail
	transition   actions.TransitionModel
	labels       actions.LabelsModel
	comment      actions.CommentModel
	assign       actions.AssignModel
	optionPicker actions.OptionPickerModel
	fieldTextM   actions.FieldTextModel
	copyM        actions.CopyModel
	addTabM      actions.AddTabModel
	editJQLM     actions.EditJQLModel
	deleteTabIdx int // tab index pending confirmation
	help         HelpOverlay
	statusLine   StatusLine
	tabBar       TabBar
	sortCursor    int             // cursor in the sort picker overlay
	detailHistory []string        // issue keys navigated in the current detail session
	detailHistIdx int             // current position in detailHistory (-1 = empty)
	detailHistView []DetailViewState // body tab/link cursor last seen at each history entry
	pendingView   *pendingViewState  // view to restore once a back/forward fetch lands
	refreshingKey string             // issue being force-refreshed from the detail view
	pendingPrefix string             // first key of a two-key vim motion (g of gg, z of zz/zt/zb)
	fields        []model.Field
	fieldSelected map[string]bool // working checkbox state (field ID → in sidebar)
	fieldOriginal map[string]bool // snapshot when overlay opened
	fieldCursor   int             // cursor row within filtered list
	fieldScroll   int             // first visible row
	fieldInput    textinput.Model
	width        int
	height       int
	globalSpinner spinner.Model
	user          string           // signed-in Jira user, shown in the title bar
	server        string           // Jira host, shown in the title bar
	now           func() time.Time // clock, swappable in tests
	pages         backend.PageFunc // list page source override, for tests
}

// New creates the root App model.
func New(cfg config.Config, configPath string, runner backend.Runner) App {
	cache := backend.NewCache()

	// Build tab states: index 0 = Search, then config tabs.
	tabs := make([]tabState, 0, 1+len(cfg.Tabs))
	tabs = append(tabs, tabState{
		name:     "Search",
		isSearch: true,
		list:     NewIssueList(cfg.List.Columns).SetLoading(false),
		search:   NewSearchInput(),
	})
	for _, t := range cfg.Tabs {
		cols := cfg.List.Columns
		if len(t.Columns) > 0 {
			cols = t.Columns
		}
		l := NewIssueList(cols)
		if t.Sort != "" {
			l = l.SetSort(t.Sort, t.SortAsc)
		}
		tabs = append(tabs, tabState{
			name: t.Name,
			jql:  t.JQL,
			list: l,
		})
	}

	tabNames := make([]string, len(tabs))
	for i, t := range tabs {
		tabNames[i] = t.name
	}

	fi := textinput.New()
	fi.Placeholder = "type to filter…"
	fi.CharLimit = 64

	gs := spinner.New()
	gs.Spinner = spinner.Dot
	gs.Style = lipgloss.NewStyle().Foreground(lipgloss.Color("#5555ff"))

	// Start on the first non-search tab if one exists.
	initialTab := 0
	if len(tabs) > 1 {
		initialTab = 1
		tabs[1].list = tabs[1].list.SetLoading(true)
		tabs[1].loadGen = 1 // Init's load
		tabs[1].triedAt = time.Now()
	} else {
		// Only the Search tab exists; focus the JQL input immediately.
		tabs[0].search = tabs[0].search.Focus()
	}

	return App{
		cfg:           cfg,
		configPath:    configPath,
		runner:        runner,
		cache:         cache,
		tabs:          tabs,
		loadSeq:       1,
		activeTab:     initialTab,
		view:          viewList,
		overlay:       overlayNone,
		detail:        NewDetail(cfg),
		help:          NewHelpOverlay(cfg.Keybindings),
		statusLine:    StatusLine{},
		tabBar:        NewTabBar(tabNames),
		fieldInput:    fi,
		globalSpinner: gs,
		detailHistIdx: -1,
		server:        backend.ServerHost(cfg.Backend.URL),
		now:           time.Now,
		keyEcho:       keyEcho{on: os.Getenv(keyEchoEnv) != ""},
	}
}

// WithUser sets the signed-in user shown in the title bar (the output of
// `jira me`).
func (a App) WithUser(user string) App {
	a.user = strings.TrimSpace(user)
	return a
}

// Init starts the spinner and triggers the initial fetch for the first non-search tab.
func (a App) Init() tea.Cmd {
	cmds := []tea.Cmd{a.globalSpinner.Tick, autoRefreshTick()}
	if a.activeTab > 0 && a.activeTab < len(a.tabs) {
		t := a.tabs[a.activeTab]
		cmds = append(cmds, a.cache.FetchListCmd(a.pageSource(a.activeTab), a.activeTab, t.loadGen, a.cacheName(a.activeTab), t.jql))
	}
	return tea.Batch(cmds...)
}

func (a App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {

	// ── window size ──────────────────────────────────────────────────────────
	case tea.WindowSizeMsg:
		a.width = msg.Width
		a.height = msg.Height - a.keyEcho.lines() // the key echo has the last line
		a = a.resizeAll()
		return a, nil

	// ── spinner tick ─────────────────────────────────────────────────────────
	case spinner.TickMsg:
		var cmd tea.Cmd
		a.globalSpinner, cmd = a.globalSpinner.Update(msg)
		for i := range a.tabs {
			a.tabs[i].list, _ = a.tabs[i].list.SpinnerTick()
		}
		a.detail, _ = a.detail.SpinnerTick()
		return a, cmd

	// ── auto-refresh tick ────────────────────────────────────────────────────
	case autoRefreshMsg:
		// Refresh the visible tab once its data is older than the cache TTL.
		// The tick also keeps the title bar's "updated … ago" current.
		if i := a.activeTab; i < len(a.tabs) && a.tabStale(i) {
			var cmd tea.Cmd
			a, cmd = a.refreshTab(i)
			return a, tea.Batch(cmd, autoRefreshTick())
		}
		return a, autoRefreshTick()

	// ── list fetched ─────────────────────────────────────────────────────────
	case backend.ListFetchedMsg:
		if msg.TabIdx < 0 || msg.TabIdx >= len(a.tabs) || msg.Gen != a.tabs[msg.TabIdx].loadGen {
			return a, nil // a page of a superseded load
		}
		tab := &a.tabs[msg.TabIdx]
		// Keep loading in the background until everything (or the cap) is in.
		more := msg.Next != "" && msg.Err == nil
		capped := more && len(msg.Issues) >= a.cfg.List.MaxIssues
		if tab.refreshing {
			// A background refresh: keep the old rows until the new list is
			// complete, then swap it in at once.
			if msg.Err != nil {
				tab.refreshing = false
				tab.refreshFailed = true
				a.statusLine = a.statusLine.SetMessage("refresh failed: "+MapCLIError(msg.Err.Error()), true)
				return a, nil
			}
			if more && !capped {
				tab.refreshLoaded, tab.refreshTotal = len(msg.Issues), msg.Total
				return a, a.cache.FetchNextPageCmd(a.pageSource(msg.TabIdx), msg.TabIdx, msg.Gen,
					a.cacheName(msg.TabIdx), tab.jql, msg.Next)
			}
			tab.refreshing = false
		}
		tab.list = tab.list.SetIssues(msg.Issues, msg.Total, msg.Stale, msg.Err).
			SetPaging(more && !capped, capped, msg.Truncated)
		tab.refreshFailed = (msg.Err != nil && len(msg.Issues) == 0) || msg.Stale
		if msg.Err == nil || msg.Stale {
			tab.fetchedAt = msg.At
		}
		if msg.Err != nil {
			a.statusLine = a.statusLine.SetMessage(MapCLIError(msg.Err.Error()), true)
		} else {
			a.statusLine = a.statusLine.ClearError()
		}
		if more && !capped {
			return a, a.cache.FetchNextPageCmd(a.pageSource(msg.TabIdx), msg.TabIdx, msg.Gen,
				a.cacheName(msg.TabIdx), tab.jql, msg.Next)
		}
		return a, nil

	// ── detail fetched ───────────────────────────────────────────────────────
	case backend.DetailFetchedMsg:
		refreshing := a.refreshingKey
		a.refreshingKey = ""
		refreshed := refreshing != "" && refreshing == msg.Issue.Key
		if msg.Err != nil && refreshing != "" && refreshing == a.detail.IssueKey() {
			// A failed refresh keeps the issue already on screen.
			a.statusLine = a.statusLine.SetMessage("refresh failed: "+MapCLIError(msg.Err.Error()), true)
			return a, nil
		}
		if msg.Err != nil {
			a.detail = a.detail.SetError(msg.Err)
			a.statusLine = a.statusLine.SetMessage(MapCLIError(msg.Err.Error()), true)
			return a, nil
		}
		a.detail = a.detail.SetIssue(msg.Issue)
		if p := a.pendingView; p != nil && p.key == msg.Issue.Key {
			a.detail = a.detail.RestoreViewState(p.view)
			a.pendingView = nil
		}
		a.statusLine = a.statusLine.ClearError()
		if refreshed {
			a.statusLine = a.statusLine.SetMessage("refreshed "+msg.Issue.Key, false)
		}
		// Fetch children and web/remote links in parallel.
		return a, tea.Batch(
			backend.FetchChildrenCmd(a.runner, msg.Issue.Key),
			backend.FetchRemoteLinksCmd(a.cfg.Backend.URL, msg.Issue.Key),
		)

	// ── children fetched ─────────────────────────────────────────────────────
	case backend.ChildrenFetchedMsg:
		if msg.Err == nil && len(msg.Children) > 0 && a.detail.IssueKey() == msg.ParentKey {
			// Sub-tasks come back both in the issue's own subtasks list and
			// from the parent query; list each issue only once.
			listed := map[string]bool{}
			for _, l := range a.detail.Issue().Links {
				if l.URL == "" {
					listed[l.Key] = true
				}
			}
			var links []model.IssueLink
			for _, ch := range msg.Children {
				if listed[ch.Key] {
					continue
				}
				links = append(links, model.IssueLink{
					Type:      "child issue",
					Key:       ch.Key,
					Summary:   ch.Summary,
					Status:    ch.Status,
					IssueType: ch.Type,
				})
			}
			if len(links) > 0 {
				a.detail = a.detail.AppendLinks(links)
			}
		}
		return a, nil

	// ── remote/web links fetched ─────────────────────────────────────────────
	case backend.RemoteLinksFetchedMsg:
		if msg.Err == nil && len(msg.Links) > 0 && a.detail.IssueKey() == msg.IssueKey {
			a.detail = a.detail.AppendLinks(msg.Links)
			var prs []string
			for _, l := range msg.Links {
				if backend.IsPullRequestURL(l.URL) {
					prs = append(prs, l.URL)
				}
			}
			if len(prs) > 0 {
				return a, backend.FetchPullRequestStatesCmd(msg.IssueKey, prs)
			}
		}
		return a, nil

	// ── pull request states fetched ──────────────────────────────────────────
	case backend.PullRequestStatesFetchedMsg:
		if a.detail.IssueKey() == msg.IssueKey {
			a.detail = a.detail.SetPullRequestStates(msg.States)
		}
		return a, nil

	// ── transitions fetched ──────────────────────────────────────────────────
	case backend.TransitionsFetchedMsg:
		a.transition = a.transition.SetTransitions(msg.Transitions, msg.Err)
		if msg.Err != nil {
			a.statusLine = a.statusLine.SetMessage(MapCLIError(msg.Err.Error()), true)
		}
		return a, nil

	// ── browser open done (no cache refetch) ────────────────────────────────
	case browserOpenDoneMsg:
		if msg.err != nil {
			a.statusLine = a.statusLine.SetMessage("open browser failed: "+msg.err.Error(), true)
		} else {
			a.statusLine = a.statusLine.SetMessage("opened in browser", false)
		}
		return a, nil

	// ── write action done ────────────────────────────────────────────────────
	case backend.WriteActionDoneMsg:
		a.overlay = overlayNone
		if msg.Err != nil {
			a.statusLine = a.statusLine.SetMessage(msg.Action+" failed: "+msg.Err.Error(), true)
			return a, nil
		}
		a.statusLine = a.statusLine.SetMessage(msg.Action+" succeeded", false)
		a.cache.Invalidate(msg.TabName, msg.IssueKey)
		var cmds []tea.Cmd
		// Re-fetch detail and the originating tab list. When the action targeted
		// a linked issue from the detail view, refresh the displayed issue instead
		// (its Links tab shows the linked issue's status).
		detailKey := msg.IssueKey
		if a.view == viewDetail && a.detail.IssueKey() != "" && a.detail.IssueKey() != msg.IssueKey {
			detailKey = a.detail.IssueKey()
			a.cache.Invalidate("", detailKey)
		}
		cmds = append(cmds, a.cache.FetchDetailCmd(a.runner, detailKey))
		for i, t := range a.tabs {
			if t.name == msg.TabName {
				var cmd tea.Cmd
				a, cmd = a.refreshTab(i)
				cmds = append(cmds, cmd)
				break
			}
		}
		return a, tea.Batch(cmds...)

	// ── search run ───────────────────────────────────────────────────────────
	case SearchRunMsg:
		a.tabs[0].jql = msg.Query
		return a.loadTab(0, true)

	// ── back to list ─────────────────────────────────────────────────────────
	case BackToListMsg:
		a.view = viewList
		a.overlay = overlayNone
		return a, nil

	// ── field discovery ──────────────────────────────────────────────────────
	case FieldsOverlayMsg:
		a.fields = msg.Fields
		a.fieldCursor = 0
		a.fieldScroll = 0
		// Snapshot current sidebar field IDs as both original and working state.
		sel := make(map[string]bool, len(a.cfg.Detail.SidebarFields))
		for _, sf := range a.cfg.Detail.SidebarFields {
			sel[sf.Field] = true
		}
		a.fieldOriginal = sel
		a.fieldSelected = make(map[string]bool, len(sel))
		for k, v := range sel {
			a.fieldSelected[k] = v
		}
		overlayW := 76
		if overlayW > a.width-4 {
			overlayW = a.width - 4
		}
		a.fieldInput.Width = overlayW - 10
		a.fieldInput.SetValue("")
		a.fieldInput.Focus()
		a.overlay = overlayFields
		return a, nil

	// ── action overlay results ───────────────────────────────────────────────
	case actions.TransitionSelectedMsg:
		a.overlay = overlayNone
		tabName := a.currentTabName()
		return a, backend.ApplyTransitionCmd(a.runner, msg.IssueKey, msg.TransitionName, tabName)

	case actions.TransitionCancelledMsg:
		a.overlay = overlayNone
		return a, nil

	// ── assign overlay messages ──────────────────────────────────────────────
	case backend.AssignSearchDoneMsg:
		a.assign = a.assign.SetResults(msg.Users, msg.Err)
		if msg.Err != nil {
			a.statusLine = a.statusLine.SetMessage("user search failed: "+msg.Err.Error(), true)
		}
		return a, nil

	case actions.AssignSearchRequestMsg:
		return a, backend.AssignSearchCmd(a.cfg.Backend.URL, msg.IssueKey, msg.Query)

	case actions.AssignConfirmedMsg:
		a.overlay = overlayNone
		tabName := a.currentTabName()
		return a, backend.DoAssignCmd(a.cfg.Backend.URL, msg.IssueKey, msg.AccountID, msg.DisplayName, tabName)

	case actions.AssignCancelledMsg:
		a.overlay = overlayNone
		return a, nil

	// ── field options fetched → route to right overlay ───────────────────────
	case backend.FieldOptionsFetchedMsg:
		if msg.Err != nil {
			a.statusLine = a.statusLine.SetMessage("field options: "+msg.Err.Error(), true)
			return a, nil
		}
		issueKey := a.detail.IssueKey()
		switch msg.FieldID {
		case "status":
			a.transition = actions.NewTransitionModel(issueKey).SetSize(a.width, a.height)
			a.overlay = overlayTransition
			return a, backend.FetchTransitionsCmd(a.runner, a.cfg.Backend.URL, issueKey)
		case "assignee":
			a.assign = actions.NewAssignModel(issueKey).SetSize(a.width, a.height)
			a.overlay = overlayAssign
			return a, nil
		case "labels":
			a.labels = actions.NewLabelsModel(issueKey).SetSize(a.width, a.height)
			a.overlay = overlayLabels
			return a, nil
		default:
			if len(msg.Options) > 0 {
				a.optionPicker = actions.NewOptionPickerModel(issueKey, msg.FieldID, msg.FieldName, msg.CurrentValue, msg.Options).SetSize(a.width, a.height)
				a.overlay = overlayOptionPicker
			} else {
				a.fieldTextM = actions.NewFieldTextModel(issueKey, msg.FieldID, msg.FieldName, msg.CurrentValue, msg.FallbackMsg).SetSize(a.width, a.height)
				a.overlay = overlayFieldText
			}
		}
		return a, nil

	// ── option picker messages ────────────────────────────────────────────────
	case actions.OptionPickedMsg:
		a.overlay = overlayNone
		tabName := a.currentTabName()
		return a, backend.EditFieldCmd(a.runner, a.cfg.Backend.URL, msg.IssueKey, msg.FieldID, msg.Value, tabName, msg.Replace)

	case actions.OptionPickCancelledMsg:
		a.overlay = overlayNone
		return a, nil

	case actions.FieldTextSubmittedMsg:
		a.overlay = overlayNone
		tabName := a.currentTabName()
		return a, backend.EditFieldCmd(a.runner, a.cfg.Backend.URL, msg.IssueKey, msg.FieldID, msg.Value, tabName, true)

	case actions.FieldTextCancelledMsg:
		a.overlay = overlayNone
		return a, nil

	case actions.LabelsSubmittedMsg:
		a.overlay = overlayNone
		tabName := a.currentTabName()
		return a, backend.AddLabelsCmd(a.runner, msg.IssueKey, msg.Labels, tabName)

	case actions.LabelsCancelledMsg:
		a.overlay = overlayNone
		return a, nil

	case actions.CommentSubmittedMsg:
		a.overlay = overlayNone
		tabName := a.currentTabName()
		return a, backend.AddCommentCmd(a.runner, msg.IssueKey, msg.Body, tabName)

	case actions.CopyConfirmedMsg:
		a.overlay = overlayNone
		if msg.Text == "" {
			a.statusLine = a.statusLine.SetMessage("nothing to copy: "+strings.Join(msg.Labels, ", ")+" is empty", true)
			return a, nil
		}
		return a, copyToClipboardCmd(msg.Text, strings.Join(msg.Labels, ", "))

	case actions.CopyCancelledMsg:
		a.overlay = overlayNone
		return a, nil

	case clipboardDoneMsg:
		m := "copied " + msg.what
		if msg.osc {
			m += " (via terminal OSC 52)"
		}
		a.statusLine = a.statusLine.SetMessage(m, false)
		return a, nil

	case actions.CommentCancelledMsg:
		a.overlay = overlayNone
		return a, nil

	case actions.AddTabSubmittedMsg:
		return a.applyAddTab(msg)

	case actions.AddTabCancelledMsg:
		a.overlay = overlayNone
		return a, nil

	case actions.EditJQLSubmittedMsg:
		a.overlay = overlayNone
		a.tabs[a.activeTab].jql = msg.JQL
		return a.loadTab(a.activeTab, true)

	case actions.EditJQLCancelledMsg:
		a.overlay = overlayNone
		return a, nil

	// ── keyboard ─────────────────────────────────────────────────────────────
	case tea.KeyMsg:
		a.keyEcho = a.keyEcho.add(msg.String(), a.now())
		return a.handleKey(msg)
	}

	// Forward to sub-models when overlays are active.
	return a.forwardToOverlay(msg)
}

// isFilterActive reports whether the fuzzy filter input bar is open on the active list tab.
func (a App) isFilterActive() bool {
	if a.view != viewList || a.activeTab >= len(a.tabs) {
		return false
	}
	tab := a.tabs[a.activeTab]
	return !tab.isSearch && tab.list.IsFilterActive()
}

// isTyping reports whether a text field in the list view has the keyboard:
// the fuzzy filter, or the Search tab's JQL bar.
func (a App) isTyping() bool {
	if a.view != viewList || a.activeTab >= len(a.tabs) {
		return false
	}
	tab := a.tabs[a.activeTab]
	return a.isFilterActive() || (tab.isSearch && tab.search.IsFocused())
}

func (a App) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// A key that can't complete a half-typed gg / zz / zt / zb cancels it.
	if !completesMotion(a.pendingPrefix, msg.String()) {
		a.pendingPrefix = ""
	}
	// Quit: ctrl+c from anywhere; q from the list or the task view unless
	// a text field has the keyboard. In dialogs q keeps its meaning (close
	// help, cancel, or a typed letter).
	switch msg.String() {
	case "ctrl+c":
		return a, tea.Quit
	case "q":
		if a.overlay == overlayNone && !a.isTyping() {
			return a, tea.Quit
		}
		if a.overlay == overlayHelp {
			a.overlay = overlayNone
			return a, nil
		}
	}

	// Escape handling.
	if msg.Type == tea.KeyEsc {
		switch {
		case a.overlay != overlayNone:
			if a.overlay == overlayTransition || a.overlay == overlayLabels ||
				a.overlay == overlayComment || a.overlay == overlayFields ||
				a.overlay == overlayFieldsConfirm {
				// Let the sub-model handle Esc.
				return a.forwardToOverlay(msg)
			}
			a.overlay = overlayNone
			return a, nil
		case a.view == viewDetail:
			a.view = viewList
			a.detailHistory = nil
			a.detailHistView = nil
			a.detailHistIdx = -1
			a.pendingView = nil
			return a, nil
		case a.view == viewList && a.activeTab < len(a.tabs):
			tab := &a.tabs[a.activeTab]
			if tab.isSearch && tab.search.IsFocused() {
				// Leave the JQL bar, keeping what was typed.
				tab.search = tab.search.Blur()
				return a, nil
			}
			if !tab.isSearch && (tab.list.IsFilterActive() || tab.list.IsFilterApplied()) {
				tab.list = tab.list.ClearFilter()
				return a, nil
			}
		}
		return a, nil
	}

	// Delegate to active overlay.
	if a.overlay != overlayNone {
		return a.forwardToOverlay(msg)
	}

	// Help toggle — skip when filter input is open.
	if !a.isFilterActive() && msg.String() == a.cfg.Keybindings.Help {
		if a.overlay == overlayHelp {
			a.overlay = overlayNone
		} else {
			a.overlay = overlayHelp
			a.help = a.help.SetContext(a.view == viewDetail)
		}
		return a, nil
	}

	if a.view == viewList {
		return a.handleListKey(msg)
	}
	return a.handleDetailKey(msg)
}

func (a App) handleListKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	a = a.sizeList(a.activeTab)
	tab := &a.tabs[a.activeTab]

	// Search tab handling.
	if tab.isSearch {
		switch msg.String() {
		case "ctrl+c":
			return a, tea.Quit
		case a.cfg.Keybindings.EditJQL:
			// The edit-JQL key focuses the JQL bar; inside it, it's just a letter.
			if !tab.search.IsFocused() {
				tab.search = tab.search.Focus()
				return a, nil
			}
			var cmd tea.Cmd
			tab.search, cmd = tab.search.Update(msg)
			return a, cmd
		case "tab", "shift+tab":
			// Allow tab switching even when JQL input is focused; fall through.
		default:
			if tab.search.IsFocused() {
				var cmd tea.Cmd
				tab.search, cmd = tab.search.Update(msg)
				return a, cmd
			}
		}
		// If list has focus, fall through to normal list key handling below.
	}

	// When fuzzy filter input is active, forward all keys to it.
	if tab.list.IsFilterActive() {
		switch msg.String() {
		case "enter":
			tab.list = tab.list.DeactivateFilter()
		case "esc":
			// Handled upstream in handleKey; shouldn't reach here, but guard just in case.
			tab.list = tab.list.ClearFilter()
		default:
			var cmd tea.Cmd
			tab.list, cmd = tab.list.UpdateFilter(msg)
			return a, cmd
		}
		return a, nil
	}

	key, wait := a.vimKey(msg)
	if wait {
		return a, nil
	}
	switch key {
	case "/":
		tab.list = tab.list.ActivateFilter()
		return a, nil

	case "j", "down":
		tab.list = tab.list.MoveDown()

	case "k", "up":
		tab.list = tab.list.MoveUp()

	case "top":
		tab.list = tab.list.MoveTop()

	case "bottom":
		tab.list = tab.list.MoveBottom()

	case "scroll-center", "scroll-top", "scroll-bottom":
		tab.list = tab.list.ScrollCursorTo(strings.TrimPrefix(key, "scroll-"))

	case "enter":
		if iss, ok := tab.list.SelectedIssue(); ok {
			a.view = viewDetail
			a.detail = a.detail.SetLoading(true)
			a = a.pushHistory(iss.Key)
			return a, a.cache.FetchDetailCmd(a.runner, iss.Key)
		}

	case "tab", "right":
		return a.switchTab(1)

	case "shift+tab", "left":
		return a.switchTab(-1)

	case a.cfg.Keybindings.ForceRefresh:
		return a.refreshTab(a.activeTab)

	case "0", "1", "2", "3", "4", "5", "6", "7", "8", "9":
		n := int(msg.String()[0] - '0')
		if n < len(a.tabs) {
			return a.switchToTab(n)
		}

	case a.cfg.Keybindings.EditJQL:
		tab := a.tabs[a.activeTab]
		a.editJQLM = actions.NewEditJQLModel(tab.name, tab.jql).SetSize(a.width, a.height)
		a.overlay = overlayEditJQL
		return a, nil

	case "+":
		a.addTabM = actions.NewAddTabModel().SetSize(a.width, a.height)
		a.overlay = overlayAddTab
		return a, nil

	case "-":
		// Cannot delete the Search tab.
		if a.activeTab > 0 {
			a.deleteTabIdx = a.activeTab
			a.overlay = overlayConfirmDelete
			return a, nil
		}

	case a.cfg.Keybindings.OpenBrowser:
		if iss, ok := tab.list.SelectedIssue(); ok {
			return a, a.openBrowserCmd(iss.Key)
		}

	case a.cfg.Keybindings.Transition:
		if iss, ok := tab.list.SelectedIssue(); ok {
			a.transition = actions.NewTransitionModel(iss.Key).SetSize(a.width, a.height)
			a.overlay = overlayTransition
			return a, backend.FetchTransitionsCmd(a.runner, a.cfg.Backend.URL, iss.Key)
		}

	case a.cfg.Keybindings.Assign:
		if iss, ok := tab.list.SelectedIssue(); ok {
			a.assign = actions.NewAssignModel(iss.Key).SetSize(a.width, a.height)
			a.overlay = overlayAssign
			return a, nil
		}

	case a.cfg.Keybindings.Copy:
		if iss, ok := tab.list.SelectedIssue(); ok {
			items := listCopyItems(tab.list.Columns(), iss, a.cfg.Backend.URL)
			a.copyM = actions.NewCopyModel("Copy · "+iss.Key, items).SetSize(a.width, a.height)
			a.overlay = overlayCopy
			return a, nil
		}

	case a.cfg.Keybindings.Sort:
		sf := a.sortableFields()
		a.sortCursor = 0
		for i, f := range sf {
			if f.ID == tab.list.SortField() {
				a.sortCursor = i
				break
			}
		}
		a.overlay = overlaySort
	}
	return a, nil
}

func (a App) handleDetailKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key, wait := a.vimKey(msg)
	if wait {
		return a, nil
	}
	switch key {
	case "enter":
		if link, ok := a.detail.SelectedLink(); ok {
			if link.URL != "" {
				return a, a.openDirectURLCmd(link.URL)
			}
			a.detail = a.detail.SetLoading(true)
			a = a.pushHistory(link.Key)
			return a, a.cache.FetchDetailCmd(a.runner, link.Key)
		}

	case "backspace", "ctrl+o":
		if a.detailHistIdx > 0 {
			return a.moveHistory(-1)
		}

	case "ctrl+i", "tab":
		if a.detailHistIdx < len(a.detailHistory)-1 {
			return a.moveHistory(1)
		}

	case "top":
		a.detail = a.detail.GotoTop()

	case "bottom":
		a.detail = a.detail.GotoBottom()

	case "scroll-center", "scroll-top", "scroll-bottom":
		// The stored detail is sized only when drawn; size it first so the
		// scroll knows the view's height.
		a.detail = a.sizedDetail().ScrollCursorTo(strings.TrimPrefix(key, "scroll-"))

	case "left":
		a.detail = a.detail.SwitchBodyTab(-1)

	case "right":
		a.detail = a.detail.SwitchBodyTab(1)

	case a.cfg.Keybindings.Transition:
		key := a.detailActionTarget()
		a.transition = actions.NewTransitionModel(key).SetSize(a.width, a.height)
		a.overlay = overlayTransition
		return a, backend.FetchTransitionsCmd(a.runner, a.cfg.Backend.URL, key)

	case a.cfg.Keybindings.Assign:
		key := a.detailActionTarget()
		a.assign = actions.NewAssignModel(key).SetSize(a.width, a.height)
		a.overlay = overlayAssign
		return a, nil

	case a.cfg.Keybindings.AddLabels:
		key := a.detail.IssueKey()
		a.labels = actions.NewLabelsModel(key).SetSize(a.width, a.height)
		a.overlay = overlayLabels
		return a, nil

	case a.cfg.Keybindings.AddComment:
		key := a.detail.IssueKey()
		m := actions.NewCommentModel(key).SetSize(a.width, a.height)
		a.comment = m
		a.overlay = overlayComment
		// If using $EDITOR, launch it immediately.
		if cmd := m.LaunchEditorCmd(); cmd != nil {
			return a, cmd
		}
		return a, nil

	case a.cfg.Keybindings.OpenBrowser:
		return a, a.openBrowserCmd(a.detail.IssueKey())

	case a.cfg.Keybindings.ForceRefresh:
		// Reload the issue (and its children, links and PR states) from Jira,
		// keeping the current body tab, link and scroll position.
		key := a.detail.IssueKey()
		if key == "" {
			return a, nil
		}
		a.cache.Invalidate("", key)
		backend.ForgetPullRequestStates()
		a.refreshingKey = key
		return a, a.cache.FetchDetailCmd(a.runner, key)

	case a.cfg.Keybindings.Copy:
		if a.detail.IssueKey() == "" {
			return a, nil
		}
		var link *model.IssueLink
		if l, ok := a.detail.SelectedLink(); ok {
			link = &l
		}
		items := detailCopyItems(a.detail.Issue(), a.cfg.Detail.SidebarFields, link, a.cfg.Backend.URL)
		a.copyM = actions.NewCopyModel("Copy · "+a.detail.IssueKey(), items).SetSize(a.width, a.height)
		a.overlay = overlayCopy
		return a, nil

	case a.cfg.Keybindings.FieldDiscover:
		key := a.detail.IssueKey()
		return a, func() tea.Msg {
			fields, err := backend.FetchAllFields(a.runner, key)
			if err != nil {
				return backend.WriteActionDoneMsg{Err: err, Action: "field discovery"}
			}
			return FieldsOverlayMsg{Fields: fields}
		}

	default:
		// Forward everything else (j/k/arrows/pgup/pgdn/ctrl+d/ctrl+u/g/G/mouse) to scroll.
		var cmd tea.Cmd
		a.detail, cmd = a.detail.Update(msg)
		return a, cmd
	}
	return a, nil
}

func (a App) forwardToOverlay(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch a.overlay {
	case overlayTransition:
		var cmd tea.Cmd
		a.transition, cmd = a.transition.Update(msg)
		return a, cmd

	case overlayAssign:
		var cmd tea.Cmd
		a.assign, cmd = a.assign.Update(msg)
		return a, cmd

	case overlayOptionPicker:
		var cmd tea.Cmd
		a.optionPicker, cmd = a.optionPicker.Update(msg)
		return a, cmd

	case overlayCopy:
		var cmd tea.Cmd
		a.copyM, cmd = a.copyM.Update(msg)
		return a, cmd

	case overlayFieldText:
		var cmd tea.Cmd
		a.fieldTextM, cmd = a.fieldTextM.Update(msg)
		return a, cmd

	case overlayLabels:
		var cmd tea.Cmd
		a.labels, cmd = a.labels.Update(msg)
		return a, cmd

	case overlayComment:
		var cmd tea.Cmd
		a.comment, cmd = a.comment.Update(msg)
		return a, cmd

	case overlayFields:
		if key, ok := msg.(tea.KeyMsg); ok {
			filtered := a.filteredFields()
			switch key.String() {
			case "down", "j":
				if a.fieldCursor < len(filtered)-1 {
					a.fieldCursor++
				}
				a = a.clampFieldScroll()
			case "up", "k":
				if a.fieldCursor > 0 {
					a.fieldCursor--
				}
				a = a.clampFieldScroll()
			case "enter":
				if len(filtered) > 0 && a.fieldCursor < len(filtered) {
					id := filtered[a.fieldCursor].ID
					a.fieldSelected[id] = !a.fieldSelected[id]
				}
			case "ctrl+e":
				if len(filtered) > 0 && a.fieldCursor < len(filtered) {
					f := filtered[a.fieldCursor]
					cur := fieldValue(a.detail.issue, f.ID)
					return a, backend.FetchFieldOptionsCmd(a.cfg.Backend.URL, a.detail.IssueKey(), f.ID, f.DisplayName, cur)
				}
			case "esc":
				if a.fieldInput.Value() != "" {
					a.fieldInput.SetValue("")
					a.fieldCursor = 0
					a.fieldScroll = 0
					return a, nil
				}
				// Check if any changes were made.
				if a.fieldChangesExist() {
					a.overlay = overlayFieldsConfirm
				} else {
					a.fieldInput.Blur()
					a.overlay = overlayNone
				}
			default:
				prev := a.fieldInput.Value()
				var cmd tea.Cmd
				a.fieldInput, cmd = a.fieldInput.Update(msg)
				if a.fieldInput.Value() != prev {
					a.fieldCursor = 0
					a.fieldScroll = 0
				}
				return a, cmd
			}
		}
		return a, nil

	case overlayFieldsConfirm:
		if key, ok := msg.(tea.KeyMsg); ok {
			switch key.String() {
			case "y", "Y":
				a = a.applyFieldChanges()
				a.fieldInput.Blur()
				a.overlay = overlayNone
			default:
				// Go back to the field list.
				a.overlay = overlayFields
			}
		}
		return a, nil

	case overlaySort:
		if key, ok := msg.(tea.KeyMsg); ok {
			sf := a.sortableFields()
			switch key.String() {
			case "down", "j":
				if a.sortCursor < len(sf)-1 {
					a.sortCursor++
				}
			case "up", "k":
				if a.sortCursor > 0 {
					a.sortCursor--
				}
			case "enter":
				if a.sortCursor < len(sf) && a.activeTab < len(a.tabs) {
					chosen := sf[a.sortCursor].ID
					tab := &a.tabs[a.activeTab]
					asc := true
					if tab.list.SortField() == chosen {
						asc = !tab.list.SortAsc() // toggle direction
					}
					tab.list = tab.list.SetSort(chosen, asc)
				}
				a.overlay = overlayNone
			}
		}
		return a, nil

	case overlayAddTab:
		var cmd tea.Cmd
		a.addTabM, cmd = a.addTabM.Update(msg)
		return a, cmd

	case overlayEditJQL:
		var cmd tea.Cmd
		a.editJQLM, cmd = a.editJQLM.Update(msg)
		return a, cmd

	case overlayConfirmDelete:
		if key, ok := msg.(tea.KeyMsg); ok {
			switch key.String() {
			case "y", "Y":
				return a.applyDeleteTab(a.deleteTabIdx)
			default:
				a.overlay = overlayNone
			}
		}
		return a, nil
	}
	return a, nil
}

func (a App) View() string {
	if a.width == 0 || !a.keyEcho.on {
		return a.screen()
	}
	// The key echo goes on the line below the screen.
	screen := a.screen()
	pad := max(a.height-lipgloss.Height(screen), 0)
	return screen + strings.Repeat("\n", pad) + "\n" + a.keyEcho.view(a.width)
}

// screen is everything but the key echo.
func (a App) screen() string {
	if a.width == 0 {
		return ""
	}

	// Compose base view.
	var base string
	switch a.view {
	case viewList:
		base = a.listView()
	case viewDetail:
		base = a.detailView()
	}

	// Overlay on top.
	switch a.overlay {
	case overlayHelp:
		return lipgloss.Place(a.width, a.height, lipgloss.Center, lipgloss.Center,
			a.help.View())
	case overlayTransition:
		return a.transition.View()
	case overlayAssign:
		return a.assign.View()
	case overlayOptionPicker:
		return a.optionPicker.View()
	case overlayCopy:
		return a.copyM.View()
	case overlayFieldText:
		return a.fieldTextM.View()
	case overlayLabels:
		return a.labels.View()
	case overlayComment:
		return a.comment.View()
	case overlayFields:
		return a.fieldsOverlayView()
	case overlayFieldsConfirm:
		return a.fieldsConfirmView()
	case overlaySort:
		return a.sortOverlayView()
	case overlayAddTab:
		return a.addTabM.View()
	case overlayEditJQL:
		return a.editJQLM.View()
	case overlayConfirmDelete:
		return a.confirmDeleteView()
	}

	return base
}

// listHeight is the number of rows available to tab i's issue list: the
// screen minus the title and tab bars, the footer and, on the Search tab,
// the JQL bar.
func (a App) listHeight(i int) int {
	b := a
	b.activeTab = i
	top := b.titleBar() + "\n" + b.tabBar.SetActive(i).SetWidth(b.width).View()
	status := b.statusLine.SetHints(b.listHints()).SetWidth(b.width).View()
	h := b.height - lipgloss.Height(top) - lipgloss.Height(status) - 1
	if tab := b.tabs[i]; tab.isSearch && tab.search.Query() != "" {
		h -= lipgloss.Height(tab.search.SetWidth(b.width).View())
	}
	return max(h, 1)
}

// sizeList gives tab i's stored list its current size, so scrolling (which
// is kept on the list) works with the real number of visible rows.
func (a App) sizeList(i int) App {
	if i >= 0 && i < len(a.tabs) && a.width > 0 {
		a.tabs[i].list = a.tabs[i].list.SetSize(a.width, a.listHeight(i))
	}
	return a
}

func (a App) listView() string {
	tab := a.tabs[a.activeTab]
	tabBarView := a.titleBar() + "\n" + a.tabBar.SetActive(a.activeTab).SetWidth(a.width).View()
	statusView := a.statusLine.SetHints(a.listHints()).SetWidth(a.width).View()

	var content string
	if tab.isSearch {
		searchView := tab.search.SetWidth(a.width).View()
		if tab.search.Query() == "" {
			// No query run yet: the input bar and how to use it.
			content = searchView + "\n" + searchHelpStyle.Render(searchEmptyHelp(tab.search.IsFocused(), a.cfg.Keybindings.EditJQL))
		} else {
			tab.list = tab.list.SetSize(a.width, a.listHeight(a.activeTab))
			content = searchView + "\n" + tab.list.View()
		}
	} else {
		tab.list = tab.list.SetSize(a.width, a.listHeight(a.activeTab))
		content = tab.list.View()
	}

	return lipgloss.JoinVertical(lipgloss.Left,
		tabBarView,
		content,
		statusView,
	)
}

// listHints are the footer hints for the list view. Each says what its key
// does; drop orders which give way first on narrow screens ("? all keys"
// always stays).
func (a App) listHints() []keyHint {
	if a.activeTab >= len(a.tabs) {
		return nil
	}
	kb := a.cfg.Keybindings
	tab := a.tabs[a.activeTab]
	if tab.isSearch && tab.search.IsFocused() {
		return []keyHint{
			{"enter", "run JQL", 0},
			{"esc", "leave field", 0},
			{"tab", "next tab", 2},
			{"ctrl+c", "quit", 1},
		}
	}
	if tab.isSearch && tab.search.Query() == "" {
		return []keyHint{
			{kb.EditJQL, "type a JQL query", 0},
			{"h/l", "prev/next tab", 2},
			{"q", "quit", 1},
			{kb.Help, "all keys", 0},
		}
	}
	if tab.list.IsFilterActive() {
		return []keyHint{
			{"", "type to filter", 2},
			{"enter", "keep filter", 0},
			{"esc", "clear filter", 0},
		}
	}

	// Movement first, then enter, then the list tools (filter, sort, edit
	// JQL). Actions on an issue (change status, assign, copy, open in
	// browser), refresh and quit are listed under "? all keys".
	hints := []keyHint{
		{"j/k", "up/down", 3},
		{"h/l", "switch tab", 2},
		{"gg/G", "top/bottom", 7},
		{"enter", "open", 1},
	}
	if tab.list.IsFilterApplied() {
		hints = append(hints,
			keyHint{"/", "edit filter", 5},
			keyHint{"esc", "clear filter", 5},
		)
	} else if !tab.isSearch {
		hints = append(hints, keyHint{"/", "filter", 5})
	}
	sort := "sort"
	if f := tab.list.SortField(); f != "" {
		dir := "▲"
		if !tab.list.SortAsc() {
			dir = "▼"
		}
		sort = "sort (" + f + " " + dir + ")"
	}
	return append(hints,
		keyHint{kb.Sort, sort, 6},
		keyHint{kb.EditJQL, "edit JQL", 4},
		keyHint{kb.Help, "all keys", 0},
	)
}

func (a App) detailView() string {
	tabBarView, statusView := a.detailChrome()
	return lipgloss.JoinVertical(lipgloss.Left,
		tabBarView,
		a.sizedDetail().View(),
		statusView,
	)
}

// detailChrome renders what surrounds the detail view: the title and tab
// bars above, the status line below.
func (a App) detailChrome() (top, bottom string) {
	top = a.titleBar() + "\n" + a.tabBar.SetActive(a.activeTab).SetWidth(a.width).View()
	bottom = a.statusLine.SetHints(a.detailHints()).SetWidth(a.width).View()
	return top, bottom
}

// sizedDetail is the detail view fitted to the space between its chrome.
func (a App) sizedDetail() Detail {
	top, bottom := a.detailChrome()
	contentH := max(a.height-lipgloss.Height(top)-lipgloss.Height(bottom), 1)
	return a.detail.SetBreadcrumb(a.detailHistory, a.detailHistIdx).
		SetSize(a.width, contentH, a.cfg.Detail.SidebarWidth)
}

// detailHints are the footer hints for the detail view (see listHints).
func (a App) detailHints() []keyHint {
	// Like the list: movement first (including history back/forward), then
	// enter and esc. Actions on the issue (change status, assign, comment,
	// labels, copy, open in browser, refresh, fields) are under "? all keys".
	link, onLink := a.detail.SelectedLink()
	move := "scroll"
	if onLink {
		move = "up/down"
	}
	hints := []keyHint{
		{"j/k", move, 3},
		{"h/l", "switch section", 2},
		{"gg/G", "top/bottom", 7},
	}
	if a.detailHistIdx > 0 {
		hints = append(hints, keyHint{"⌫/ctrl+o", "back", 4})
	}
	if a.detailHistIdx < len(a.detailHistory)-1 {
		hints = append(hints, keyHint{"ctrl+i", "forward", 5})
	}
	if onLink {
		open := "open " + link.Key
		if link.URL != "" {
			open = "open in browser"
		}
		hints = append(hints, keyHint{"enter", open, 1})
	}
	return append(hints,
		keyHint{"esc", "list", 6},
		keyHint{a.cfg.Keybindings.Help, "all keys", 0},
	)
}

func (a App) filteredFields() []model.Field {
	q := strings.ToLower(a.fieldInput.Value())
	if q == "" {
		return a.fields
	}
	out := make([]model.Field, 0, len(a.fields))
	for _, f := range a.fields {
		val := strings.ToLower(fieldValue(a.detail.issue, f.ID))
		if strings.Contains(strings.ToLower(f.DisplayName), q) ||
			strings.Contains(strings.ToLower(f.ID), q) ||
			strings.Contains(val, q) {
			out = append(out, f)
		}
	}
	return out
}

func (a App) fieldPageHeight() int {
	// Fixed overhead: padding(2) + title(1) + filter+blank(2) + counter(1) + blank+hint(2) = 8
	// Border adds 2 more, terminal margin 2 → total budget a.height - 12 for rows.
	h := a.height - 12
	if h < 1 {
		h = 1
	}
	return h
}

func (a App) clampFieldScroll() App {
	pageH := a.fieldPageHeight()
	if a.fieldCursor < a.fieldScroll {
		a.fieldScroll = a.fieldCursor
	}
	if a.fieldCursor >= a.fieldScroll+pageH {
		a.fieldScroll = a.fieldCursor - pageH + 1
	}
	return a
}

func (a App) fieldChangesExist() bool {
	for id, sel := range a.fieldSelected {
		if sel != a.fieldOriginal[id] {
			return true
		}
	}
	for id, orig := range a.fieldOriginal {
		if orig != a.fieldSelected[id] {
			return true
		}
	}
	return false
}

// applyFieldChanges rebuilds cfg.Detail.SidebarFields from fieldSelected,
// persists the config, and rebuilds the detail sidebar.
func (a App) applyFieldChanges() App {
	// Preserve existing entries (including custom labels) for kept fields,
	// then append newly added fields at the end.
	kept := make([]config.SidebarField, 0, len(a.cfg.Detail.SidebarFields))
	for _, sf := range a.cfg.Detail.SidebarFields {
		if a.fieldSelected[sf.Field] {
			kept = append(kept, sf)
		}
	}
	for _, f := range a.fields {
		if a.fieldSelected[f.ID] && !a.fieldOriginal[f.ID] {
			kept = append(kept, config.SidebarField{Field: f.ID})
		}
	}
	a.cfg.Detail.SidebarFields = kept

	if err := config.Save(a.configPath, a.cfg); err != nil {
		a.statusLine = a.statusLine.SetMessage("sidebar saved (config write failed: "+err.Error()+")", true)
	} else {
		a.statusLine = a.statusLine.SetMessage("sidebar fields updated", false)
	}

	// Swap only the sidebar so the loaded issue and scroll position are preserved.
	a.detail.sidebar = NewSidebar(a.cfg.Detail.SidebarFields)
	return a
}

func (a App) fieldsOverlayView() string {
	filtered := a.filteredFields()
	pageH := a.fieldPageHeight()

	overlayW := 76
	if overlayW > a.width-4 {
		overlayW = a.width - 4
	}
	// inner = overlayW minus border(2) and padding(2*2)
	innerW := overlayW - 6
	// fixed columns: checkbox(4) + name(18) + gap(2) + id(14) + gap(2) = 40
	const fixedCols = 40
	valueW := innerW - fixedCols
	if valueW < 4 {
		valueW = 4
	}

	checkedStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#00cc44")).Bold(true)
	uncheckedStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#555555"))
	nameStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#dddddd")).Width(18)
	idStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#666666")).Width(14)
	valueStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#aaaaff")).Italic(true)
	cursorBg := lipgloss.NewStyle().Background(lipgloss.Color("#222255"))

	var sb strings.Builder
	sb.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("#ffffff")).Bold(true).
		Render("Sidebar Fields") + "\n")
	filterPrompt := lipgloss.NewStyle().Foreground(lipgloss.Color("#5555ff")).Bold(true).Render("/")
	sb.WriteString(filterPrompt + " " + a.fieldInput.View() + "\n\n")

	if len(filtered) == 0 {
		sb.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("#666666")).
			Italic(true).Render("  no matches\n"))
	} else {
		start := a.fieldScroll
		if start > len(filtered) {
			start = len(filtered)
		}
		end := start + pageH
		if end > len(filtered) {
			end = len(filtered)
		}

		const nameW, idW = 18, 14
		rowW := innerW
		for i, f := range filtered[start:end] {
			abs := start + i
			var checkbox string
			if a.fieldSelected[f.ID] {
				checkbox = checkedStyle.Render("[x]")
			} else {
				checkbox = uncheckedStyle.Render("[ ]")
			}
			// Truncate each column to its fixed width so the row never wraps.
			name := f.DisplayName
			if len(name) > nameW {
				name = name[:nameW-1] + "…"
			}
			id := f.ID
			if len(id) > idW {
				id = id[:idW-1] + "…"
			}
			val := fieldValue(a.detail.issue, f.ID)
			if len(val) > valueW {
				val = val[:valueW-1] + "…"
			}
			row := checkbox + " " +
				nameStyle.Render(name) + "  " +
				idStyle.Render(id) + "  " +
				valueStyle.Render(val)
			if abs == a.fieldCursor {
				row = cursorBg.Width(rowW).Render(row)
			}
			sb.WriteString(row + "\n")
		}
		if len(filtered) > pageH {
			sb.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("#666666")).
				Render(fmt.Sprintf("  %d/%d\n", a.fieldCursor+1, len(filtered))))
		}
	}

	hint := lipgloss.NewStyle().Foreground(lipgloss.Color("#555555")).
		Render("↑/↓ j/k navigate · Enter toggle sidebar · ctrl+e edit value · type filter · Esc done")
	sb.WriteString("\n" + hint)

	// MaxHeight fires AFTER the border is applied, so it constrains the total
	// overlay height (content + padding + border). Cap at a.height-2 to leave
	// one terminal row of margin on each side for lipgloss.Place centering.
	maxH := a.height - 2
	if maxH < 10 {
		maxH = 10
	}
	overlay := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#5555ff")).
		Padding(1, 2).
		Background(lipgloss.Color("#111111")).
		Width(overlayW).
		MaxHeight(maxH).Render(sb.String())

	return lipgloss.Place(a.width, a.height, lipgloss.Center, lipgloss.Center, overlay)
}

func (a App) fieldsConfirmView() string {
	addStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#00cc44"))
	removeStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#ff4444"))
	nameStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#dddddd"))

	// Build a display-name lookup.
	nameOf := make(map[string]string, len(a.fields))
	for _, f := range a.fields {
		nameOf[f.ID] = f.DisplayName
	}

	var added, removed []string
	for id, sel := range a.fieldSelected {
		if sel && !a.fieldOriginal[id] {
			n := nameOf[id]
			if n == "" {
				n = id
			}
			added = append(added, n+" ("+id+")")
		}
	}
	for id, orig := range a.fieldOriginal {
		if orig && !a.fieldSelected[id] {
			n := nameOf[id]
			if n == "" {
				n = id
			}
			removed = append(removed, n+" ("+id+")")
		}
	}

	var sb strings.Builder
	sb.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("#ffffff")).Bold(true).
		Render("Apply sidebar changes?") + "\n\n")

	if len(added) > 0 {
		sb.WriteString(nameStyle.Render("  Added:") + "\n")
		for _, n := range added {
			sb.WriteString(addStyle.Render("    + "+n) + "\n")
		}
	}
	if len(removed) > 0 {
		sb.WriteString(nameStyle.Render("  Removed:") + "\n")
		for _, n := range removed {
			sb.WriteString(removeStyle.Render("    - "+n) + "\n")
		}
	}

	hint := lipgloss.NewStyle().Foreground(lipgloss.Color("#888888")).
		Render("\n  Press y to confirm, any other key to go back")
	sb.WriteString(hint)

	overlayW := 60
	if overlayW > a.width-4 {
		overlayW = a.width - 4
	}
	overlay := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#ffaa00")).
		Padding(1, 2).
		Background(lipgloss.Color("#111111")).
		Width(overlayW).Render(sb.String())

	return lipgloss.Place(a.width, a.height, lipgloss.Center, lipgloss.Center, overlay)
}

func (a App) switchTab(dir int) (tea.Model, tea.Cmd) {
	next := a.activeTab + dir
	if next < 0 {
		next = len(a.tabs) - 1
	}
	if next >= len(a.tabs) {
		next = 0
	}
	return a.switchToTab(next)
}

func (a App) switchToTab(idx int) (tea.Model, tea.Cmd) {
	if idx < 0 || idx >= len(a.tabs) {
		return a, nil
	}
	a.activeTab = idx
	tab := a.tabs[idx]
	if tab.isSearch {
		// The JQL bar is not focused on arrival, so h/l, digits and q keep
		// working; the edit-JQL key (e) focuses it, as on any other tab.
		return a, nil
	}
	return a.showTab(idx)
}

// showTab brings tab i's list up to date on arrival: a tab never loaded
// loads (from the cache when fresh), a stale one refreshes in the
// background, and a fresh one or one already loading is left alone.
func (a App) showTab(i int) (App, tea.Cmd) {
	t := a.tabs[i]
	switch {
	case t.isSearch && t.jql == "":
		return a, nil
	case t.fetchedAt.IsZero() && t.triedAt.IsZero(): // never loaded
		return a.loadTab(i, false)
	case a.tabBusy(i):
		return a, nil
	case t.fetchedAt.IsZero() && len(t.list.allIssues) == 0: // a failed first load
		return a.loadTab(i, false)
	case t.fetchedAt.IsZero(), a.tabStale(i):
		return a.refreshTab(i)
	}
	return a, nil
}

// pushHistory records a new navigation target, truncating any forward history.
func (a App) pushHistory(key string) App {
	a = a.saveHistoryView()
	// Keep everything up to (and including) current position, then append new key.
	a.detailHistory = append(a.detailHistory[:a.detailHistIdx+1], key)
	a.detailHistView = append(a.detailHistView[:a.detailHistIdx+1], DetailViewState{})
	a.detailHistIdx = len(a.detailHistory) - 1
	a.pendingView = nil
	return a
}

// saveHistoryView remembers the current body tab/link cursor for the current
// history entry, so coming back to it lands where the user left.
func (a App) saveHistoryView() App {
	if a.detailHistIdx >= 0 && a.detailHistIdx < len(a.detailHistView) {
		views := append([]DetailViewState(nil), a.detailHistView...)
		views[a.detailHistIdx] = a.detail.ViewState()
		a.detailHistView = views
	}
	return a
}

// moveHistory navigates back (dir=-1) or forward (dir=1) in the detail
// history and restores that entry's body tab and link cursor once it loads.
func (a App) moveHistory(dir int) (App, tea.Cmd) {
	a = a.saveHistoryView()
	a.detailHistIdx += dir
	key := a.detailHistory[a.detailHistIdx]
	a.pendingView = &pendingViewState{key: key, view: a.detailHistView[a.detailHistIdx]}
	a.detail = a.detail.SetLoading(true)
	return a, a.cache.FetchDetailCmd(a.runner, key)
}

// navKey returns the key name used to dispatch msg in the list and detail
// views. Like j/k for down/up, h/l move left/right (previous/next tab or body
// section), so they are reported as "left"/"right" unless the user has bound
// an action to them in the config, in which case the action wins.
func (a App) navKey(msg tea.KeyMsg) string {
	k := msg.String()
	if (k != "h" && k != "l") || a.boundToAction(k) {
		return k
	}
	if k == "h" {
		return "left"
	}
	return "right"
}

// twoKeyMotions are the vim motions typed as a prefix and a second key.
var twoKeyMotions = map[string]string{
	"gg": "top",
	"zz": "scroll-center", // the cursor row to the middle of the screen
	"zt": "scroll-top",    // … to the top
	"zb": "scroll-bottom", // … to the bottom
}

// completesMotion reports whether key finishes a motion started with prefix.
func completesMotion(prefix, key string) bool {
	_, ok := twoKeyMotions[prefix+key]
	return prefix != "" && ok
}

// vimKey resolves the vim-style motions on top of navKey: gg is "top", G is
// "bottom", and zz / zt / zb scroll the cursor row to the middle / top /
// bottom of the screen (g, G and z only when not bound to an action). After
// a prefix (g or z) it returns wait=true and remembers it; the next key
// completes or cancels the motion.
func (a *App) vimKey(msg tea.KeyMsg) (key string, wait bool) {
	if p := a.pendingPrefix; p != "" {
		a.pendingPrefix = ""
		if motion, ok := twoKeyMotions[p+msg.String()]; ok {
			return motion, false
		}
	}
	key = a.navKey(msg)
	switch {
	case (key == "g" || key == "z") && !a.boundToAction(key):
		a.pendingPrefix = key
		return "", true
	case key == "G" && !a.boundToAction("G"):
		return "bottom", false
	}
	return key, false
}

// boundToAction reports whether a configured keybinding uses key.
func (a App) boundToAction(key string) bool {
	kb := a.cfg.Keybindings
	for _, k := range []string{kb.Transition, kb.AddLabels, kb.AddComment, kb.Assign, kb.OpenBrowser,
		kb.FieldDiscover, kb.ForceRefresh, kb.Help, kb.Sort, kb.Copy, kb.EditJQL} {
		if k == key {
			return true
		}
	}
	return false
}

// loadTab starts a fresh load of tab i (from the cache when force is false
// and the cached list is fresh). Earlier loads of the tab are superseded.
// loadTab loads tab i from scratch, with the spinner up until the first page
// arrives: for a new tab or new JQL. force skips the cache.
func (a App) loadTab(i int, force bool) (App, tea.Cmd) {
	t := &a.tabs[i]
	a.loadSeq++
	t.loadGen = a.loadSeq
	t.refreshing = false
	t.triedAt = a.now()
	t.list = t.list.SetLoading(true)
	fetch := a.cache.ForceFetchListCmd
	if !force {
		fetch = a.cache.FetchListCmd
	}
	return a, fetch(a.pageSource(i), i, t.loadGen, a.cacheName(i), t.jql)
}

// refreshTab reloads tab i from Jira in the background, keeping its rows on
// screen until the new list is complete. A tab with nothing shown yet loads
// normally.
func (a App) refreshTab(i int) (App, tea.Cmd) {
	t := &a.tabs[i]
	if len(t.list.allIssues) == 0 || t.list.loading {
		return a.loadTab(i, true)
	}
	a.loadSeq++
	t.loadGen = a.loadSeq
	t.refreshing = true
	t.refreshLoaded, t.refreshTotal = 0, 0
	t.triedAt = a.now()
	t.list = t.list.SetPaging(false, t.list.capped, t.list.truncated) // a superseded load stops
	return a, a.cache.ForceFetchListCmd(a.pageSource(i), i, t.loadGen, a.cacheName(i), t.jql)
}

// tabBusy reports whether tab i has a load or refresh running.
func (a App) tabBusy(i int) bool {
	t := a.tabs[i]
	return t.refreshing || t.list.loading || t.list.loadingMore
}

// tabStale reports whether tab i is due an automatic refresh: its data (or
// its last attempt, if that failed) is older than the cache TTL.
func (a App) tabStale(i int) bool {
	t := a.tabs[i]
	if a.tabBusy(i) || (t.fetchedAt.IsZero() && t.triedAt.IsZero()) || (t.isSearch && t.jql == "") {
		return false
	}
	last := t.fetchedAt
	if t.triedAt.After(last) {
		last = t.triedAt
	}
	return a.now().Sub(last) >= a.cache.ListTTL()
}

// autoRefreshEvery is how often the visible tab is checked for staleness.
const autoRefreshEvery = 10 * time.Second

type autoRefreshMsg struct{}

func autoRefreshTick() tea.Cmd {
	return tea.Tick(autoRefreshEvery, func(time.Time) tea.Msg { return autoRefreshMsg{} })
}

// cacheName is the key tab i's list is cached under.
func (a App) cacheName(i int) string {
	if t := a.tabs[i]; t.isSearch {
		return "Search:" + t.jql
	}
	return a.tabs[i].name
}

// pageSource fetches pages of tab i's list, asking only for the fields its
// rows and columns use.
func (a App) pageSource(i int) backend.PageFunc {
	if a.pages != nil {
		return a.pages
	}
	fields := append([]string(nil), backend.ListFields...)
	for _, c := range a.tabs[i].list.Columns() {
		switch c.Field {
		case "key", "type", "summary", "priority", "status", "assignee", "duedate", "created", "updated":
		default:
			fields = append(fields, c.Field)
		}
	}
	return backend.SearchPages(a.runner, a.cfg.Backend.URL, fields)
}

// detailActionTarget returns the issue key that move/assign should act on in
// the detail view: the highlighted linked Jira issue on the Links tab, or the
// displayed issue otherwise.
func (a App) detailActionTarget() string {
	if link, ok := a.detail.SelectedLink(); ok && link.URL == "" && link.Key != "" {
		return link.Key
	}
	return a.detail.IssueKey()
}

func (a App) currentTabName() string {
	if a.activeTab < len(a.tabs) {
		return a.tabs[a.activeTab].name
	}
	return ""
}

// applyAddTab adds the new tab to in-memory state, saves config, and fetches.
func (a App) applyAddTab(msg actions.AddTabSubmittedMsg) (tea.Model, tea.Cmd) {
	a.overlay = overlayNone

	newTab := tabState{
		name: msg.Name,
		jql:  msg.JQL,
		list: NewIssueList(a.cfg.List.Columns).SetLoading(true),
	}
	a.tabs = append(a.tabs, newTab)

	// Update tab bar names.
	names := make([]string, len(a.tabs))
	for i, t := range a.tabs {
		names[i] = t.name
	}
	a.tabBar = NewTabBar(names)

	// Persist to config.
	a.cfg.Tabs = append(a.cfg.Tabs, config.Tab{Name: msg.Name, JQL: msg.JQL})
	if err := config.Save(a.configPath, a.cfg); err != nil {
		a.statusLine = a.statusLine.SetMessage("tab added (config save failed: "+err.Error()+")", true)
	} else {
		a.statusLine = a.statusLine.SetMessage("tab "+msg.Name+" added and saved", false)
	}

	newIdx := len(a.tabs) - 1
	a.activeTab = newIdx
	return a.loadTab(newIdx, true)
}

// applyDeleteTab removes a tab, saves config, and switches to an adjacent tab.
func (a App) applyDeleteTab(idx int) (tea.Model, tea.Cmd) {
	a.overlay = overlayNone
	if idx <= 0 || idx >= len(a.tabs) {
		return a, nil
	}

	tabName := a.tabs[idx].name

	// Remove from runtime state. Loads running for the tabs that shift left
	// deliver to their old index, so they are dropped and those tabs load
	// again when shown.
	a.tabs = append(a.tabs[:idx], a.tabs[idx+1:]...)
	for i := idx; i < len(a.tabs); i++ {
		if t := &a.tabs[i]; a.tabBusy(i) {
			t.loadGen = -1
			t.refreshing = false
			t.fetchedAt, t.triedAt = time.Time{}, time.Time{}
			t.list = t.list.SetLoading(false).SetPaging(false, t.list.capped, t.list.truncated)
		}
	}

	// Remove from config (config index = runtime index - 1, since tab 0 is Search).
	cfgIdx := idx - 1
	if cfgIdx >= 0 && cfgIdx < len(a.cfg.Tabs) {
		a.cfg.Tabs = append(a.cfg.Tabs[:cfgIdx], a.cfg.Tabs[cfgIdx+1:]...)
	}

	// Update tab bar.
	names := make([]string, len(a.tabs))
	for i, t := range a.tabs {
		names[i] = t.name
	}
	a.tabBar = NewTabBar(names)

	// Persist.
	if err := config.Save(a.configPath, a.cfg); err != nil {
		a.statusLine = a.statusLine.SetMessage("tab removed (config save failed: "+err.Error()+")", true)
	} else {
		a.statusLine = a.statusLine.SetMessage("tab "+tabName+" removed", false)
	}

	// Switch to adjacent tab.
	a.activeTab = idx
	if a.activeTab >= len(a.tabs) {
		a.activeTab = len(a.tabs) - 1
	}
	if a.activeTab < 0 {
		a.activeTab = 0
	}

	return a.showTab(a.activeTab)
}

type sortableField struct {
	ID    string
	Label string
}

// sortableFields returns the list of fields the user can sort by:
// all configured list columns plus created and updated.
func (a App) sortableFields() []sortableField {
	seen := make(map[string]bool)
	fields := make([]sortableField, 0, len(a.cfg.List.Columns)+2)
	for _, c := range a.cfg.List.Columns {
		if seen[c.Field] {
			continue
		}
		seen[c.Field] = true
		label := c.Label
		if label == "" {
			if l, ok := columnDefaultLabels[c.Field]; ok {
				label = l
			} else {
				label = c.Field
			}
		}
		fields = append(fields, sortableField{ID: c.Field, Label: label})
	}
	for _, extra := range []sortableField{
		{ID: "created", Label: "Created"},
		{ID: "updated", Label: "Updated"},
	} {
		if !seen[extra.ID] {
			fields = append(fields, extra)
		}
	}
	return fields
}

func (a App) sortOverlayView() string {
	sf := a.sortableFields()
	var currentField string
	var currentAsc bool
	if a.activeTab < len(a.tabs) {
		tab := a.tabs[a.activeTab]
		currentField = tab.list.SortField()
		currentAsc = tab.list.SortAsc()
	}

	cursorBg := lipgloss.NewStyle().Background(lipgloss.Color("#222255")).Foreground(lipgloss.Color("#ffffff")).Bold(true)
	activeStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#00cc44")).Bold(true)
	normalStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#dddddd"))
	dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#555555"))

	var sb strings.Builder
	sb.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color("#ffffff")).Bold(true).Render("Sort by") + "\n\n")

	const rowW = 28
	for i, f := range sf {
		var indicator string
		if f.ID == currentField {
			if currentAsc {
				indicator = activeStyle.Render("▲ ")
			} else {
				indicator = activeStyle.Render("▼ ")
			}
		} else {
			indicator = dimStyle.Render("  ")
		}
		label := normalStyle.Render(fmt.Sprintf("%-*s", rowW-2, f.Label))
		row := indicator + label
		if i == a.sortCursor {
			row = cursorBg.Width(rowW).Render(indicator + fmt.Sprintf("%-*s", rowW-2, f.Label))
		}
		sb.WriteString(row + "\n")
	}

	hint := dimStyle.Render("\nj/k select · Enter apply · same field reverses · Esc close")
	sb.WriteString(hint)

	overlay := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#5555ff")).
		Padding(1, 2).
		Background(lipgloss.Color("#111111")).
		Width(rowW + 8).Render(sb.String())

	return lipgloss.Place(a.width, a.height, lipgloss.Center, lipgloss.Center, overlay)
}

// confirmDeleteView renders the "are you sure?" overlay.
func (a App) confirmDeleteView() string {
	if a.deleteTabIdx <= 0 || a.deleteTabIdx >= len(a.tabs) {
		return ""
	}
	tabName := a.tabs[a.deleteTabIdx].name

	overlayW := 52
	if overlayW > a.width-4 {
		overlayW = a.width - 4
	}

	title := lipgloss.NewStyle().Foreground(lipgloss.Color("#ff4444")).Bold(true).
		Render("Delete Tab")
	msg := lipgloss.NewStyle().Foreground(lipgloss.Color("#dddddd")).
		Render(fmt.Sprintf("Delete tab %q?", tabName))
	hint := lipgloss.NewStyle().Foreground(lipgloss.Color("#888888")).
		Render("Press y to confirm, any other key to cancel")

	content := title + "\n\n" + msg + "\n\n" + hint
	overlay := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#ff4444")).
		Padding(1, 2).
		Background(lipgloss.Color("#111111")).
		Width(overlayW).Render(content)

	return lipgloss.Place(a.width, a.height, lipgloss.Center, lipgloss.Center, overlay)
}

func (a App) openDirectURLCmd(url string) tea.Cmd {
	return func() tea.Msg {
		var err error
		switch runtime.GOOS {
		case "darwin":
			err = exec.Command("open", url).Start()
		default:
			err = exec.Command("xdg-open", url).Start()
		}
		return browserOpenDoneMsg{err: err}
	}
}

func (a App) openBrowserCmd(key string) tea.Cmd {
	baseURL := strings.TrimRight(a.cfg.Backend.URL, "/")
	cli := a.cfg.Backend.CLI
	return func() tea.Msg {
		var err error
		if baseURL != "" {
			// Use configured base URL + xdg-open / open.
			url := baseURL + "/browse/" + key
			switch runtime.GOOS {
			case "darwin":
				err = exec.Command("open", url).Start()
			default:
				err = exec.Command("xdg-open", url).Start()
			}
		} else {
			// Fall back to the CLI's own open command.
			err = exec.Command(cli, "open", key).Start()
		}
		return browserOpenDoneMsg{err: err}
	}
}

func (a App) resizeAll() App {
	for i := range a.tabs {
		a = a.sizeList(i)
	}
	a.tabBar = a.tabBar.SetWidth(a.width)
	a.help = a.help.SetSize(a.width, a.height)
	a.statusLine = a.statusLine.SetWidth(a.width)
	// Only resize overlay sub-models that are currently active; the others
	// hold a zero-value list/input model until first opened and would panic.
	switch a.overlay {
	case overlayTransition:
		a.transition = a.transition.SetSize(a.width, a.height)
	case overlayAssign:
		a.assign = a.assign.SetSize(a.width, a.height)
	case overlayLabels:
		a.labels = a.labels.SetSize(a.width, a.height)
	case overlayComment:
		a.comment = a.comment.SetSize(a.width, a.height)
	case overlayAddTab:
		a.addTabM = a.addTabM.SetSize(a.width, a.height)
	case overlayEditJQL:
		a.editJQLM = a.editJQLM.SetSize(a.width, a.height)
	case overlayCopy:
		a.copyM = a.copyM.SetSize(a.width, a.height)
	}
	for i := range a.tabs {
		if a.tabs[i].isSearch {
			a.tabs[i].search = a.tabs[i].search.SetWidth(a.width)
		}
	}
	return a
}
