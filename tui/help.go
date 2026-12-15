package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/clobrano/jira-tabbed-tui/config"
)

var (
	helpTitleStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#ffffff")).
			Background(lipgloss.Color("#5555ff")).
			Bold(true).
			Padding(0, 2)

	helpSectionStyle = lipgloss.NewStyle().
				Foreground(lipgloss.Color("#aaaaaa")).
				Bold(true).
				MarginTop(1)

	helpKeyStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#5555ff")).
			Width(18).
			Bold(true)

	helpDescStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#dddddd"))

	helpOverlayStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(lipgloss.Color("#5555ff")).
				Padding(1, 2).
				Background(lipgloss.Color("#111111"))
)

// HelpOverlay renders the keybindings reference panel.
type HelpOverlay struct {
	kb       config.Keybindings
	inDetail bool
	width    int
	height   int
}

func NewHelpOverlay(kb config.Keybindings) HelpOverlay {
	return HelpOverlay{kb: kb}
}

func (h HelpOverlay) SetContext(inDetail bool) HelpOverlay {
	h.inDetail = inDetail
	return h
}

func (h HelpOverlay) SetSize(w, ww int) HelpOverlay {
	h.width = w
	h.height = ww
	return h
}

type binding struct{ key, desc string }

func (h HelpOverlay) View() string {
	var sb strings.Builder

	sb.WriteString(helpTitleStyle.Render(" Keybindings "))
	sb.WriteString("\n")

	nav := []binding{
		{"j / ↓", "Move down"},
		{"k / ↑", "Move up"},
		{"gg / G", "Go to top / bottom (rows, links or text)"},
		{"zz / zt / zb", "Scroll the cursor row to middle / top / bottom"},
		{"Tab / h l / ← →", "Next / prev tab"},
		{"0–9", "Jump to tab by index"},
		{"+", "Add new tab"},
		{"-", "Delete current tab"},
		{h.kb.EditJQL, "Edit tab JQL (Search tab: type a query)"},
		{"/", "Fuzzy-filter loaded rows"},
		{"Enter", "Open issue detail"},
		{h.kb.ForceRefresh, "Refresh current tab"},
		{h.kb.Help + " / Esc", "Close this overlay"},
		{"q / Ctrl+C", "Quit"},
	}
	sb.WriteString(h.section("Navigation", nav))

	if h.inDetail {
		detail := []binding{
			{"Esc", "Back to list (clears history)"},
			{"ctrl+d / ctrl+u", "Page down / up"},
			{"⌫  /  ctrl+o", "Navigate back (to the tab and link you left)"},
			{"ctrl+i", "Navigate forward in history"},
			{"h l / ← →", "Switch body tab (Description / Comments / Links)"},
			{"Enter", "Open linked issue (on Links tab)"},
			{h.kb.OpenBrowser, "Open in browser"},
			{h.kb.Transition, "Move status (of selected link on Links tab)"},
			{h.kb.Assign, "Assign issue (selected link on Links tab)"},
			{h.kb.AddLabels, "Add labels"},
			{h.kb.AddComment, "Add comment"},
			{h.kb.Copy, "Copy fields / URL to clipboard"},
			{h.kb.ForceRefresh, "Refresh this issue from Jira"},
			{h.kb.FieldDiscover, "List all fields (ctrl+e edits one)"},
		}
		sb.WriteString(h.section("Detail View", detail))
	}
	if !h.inDetail {
		listExtra := []binding{
			{h.kb.OpenBrowser, "Open in browser (without entering detail)"},
			{h.kb.Transition, "Move status"},
			{h.kb.Assign, "Assign issue"},
			{h.kb.Copy, "Copy column values / URL to clipboard"},
			{h.kb.Sort, "Sort list"},
		}
		sb.WriteString(h.section("List View", listExtra))
	}

	content := sb.String()
	overlayW := 64
	if h.width > 0 && overlayW > h.width-4 {
		overlayW = h.width - 4
	}
	return lipgloss.Place(
		h.width, h.height,
		lipgloss.Center, lipgloss.Center,
		helpOverlayStyle.Width(overlayW).Render(content),
	)
}

func (h HelpOverlay) section(title string, bindings []binding) string {
	var sb strings.Builder
	sb.WriteString(helpSectionStyle.Render(title))
	sb.WriteString("\n")
	for _, b := range bindings {
		sb.WriteString(fmt.Sprintf("%s%s\n",
			helpKeyStyle.Render(b.key),
			helpDescStyle.Render(b.desc)))
	}
	return sb.String()
}
