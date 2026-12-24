package app

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// The ? overlay.
//
// The one-line hint strip at the bottom of each view is a reminder, not a
// reference: it fits about ten bindings and the TUI now has more than thirty
// across five modals. Rather than growing the strip until it wraps, ? lists
// all of them grouped by where they apply - and says what each one does to the
// machine, which is the part a single letter cannot.
//
// Written as data rather than assembled from the switch statements on purpose.
// Deriving it would guarantee the list matches the code and guarantee nothing
// about whether it is worth reading; the thing worth saying about `h` is not
// "calls requestAction(actionStop)" but that it leaves the daemon down.

type helpModal struct {
	open   bool
	scroll int
}

// helpSection is one group of bindings.
type helpSection struct {
	title string
	rows  []helpRow
}

type helpRow struct{ keys, what string }

func helpSections() []helpSection {
	return []helpSection{
		{
			title: "List",
			rows: []helpRow{
				{keys: "↑/↓ or k/j", what: "move between daemons"},
				{keys: keyEnter, what: "show the selected daemon's full detail"},
				{keys: "l", what: "open its log files"},
				{keys: "r", what: "refresh every row and the header now"},
				{keys: "q or " + keyEscape, what: "quit"},
			},
		},
		{
			title: "Acting on the selected daemon",
			rows: []helpRow{
				{keys: "s", what: "start it"},
				{keys: "h", what: "halt it - it stays down until started again"},
				{keys: "R", what: "restart it (kickstart, or stop+start without a label)"},
				{keys: "e", what: "enable: clear launchd's persisted disable override"},
				{keys: "d", what: "disable: persist it across reboots. Needs a label"},
				{keys: "y", what: "confirm, when halting or disabling alpaca or unbound"},
			},
		},
		{
			title: "Switching and editing",
			rows: []helpRow{
				{keys: "S", what: "switch context - runs the full switch and streams its output"},
				{keys: "D", what: "choose a daemon to edit, or add one"},
				{keys: "C", what: "choose a context to edit, or add one"},
				{keys: "?", what: "this list"},
			},
		},
		{
			title: "In the D / C chooser",
			rows: []helpRow{
				{keys: "↑/↓", what: "move between entries"},
				{keys: keyEnter, what: "edit the one under the cursor, or \"+ new\" to add"},
				{keys: keyEscape, what: "back to the list"},
			},
		},
		{
			title: "In an editor",
			rows: []helpRow{
				{keys: "↑/↓", what: "move between fields"},
				{keys: keyEnter, what: "edit a text field, or open a choice/daemon list"},
				{keys: "x", what: "clear the selected field"},
				{keys: "ctrl+s", what: "save and write the config file"},
				{keys: keyEscape, what: "leave without saving"},
			},
		},
		{
			title: "In a choice or daemon list",
			rows: []helpRow{
				{keys: "space", what: "toggle, for a multi-select daemon list"},
				{keys: keyEnter, what: "accept the selection"},
				{keys: keyEscape, what: "discard it"},
			},
		},
		{
			title: "In the log viewer (l)",
			rows: []helpRow{
				{keys: "↑/↓, pgup/pgdn", what: "scroll"},
				{keys: "tab", what: "switch between the main and stderr log"},
				{keys: "f", what: "follow the file; scrolling up turns it off again"},
				{keys: "r", what: "re-read it now"},
				{keys: keyEscape + " or l", what: "close"},
			},
		},
	}
}

// helpLines renders the sections into the lines the overlay scrolls.
func helpLines() []string {
	var lines []string
	width := 0
	for _, section := range helpSections() {
		for _, row := range section.rows {
			width = max(width, len(row.keys))
		}
	}
	for i, section := range helpSections() {
		if i > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, styleHeader.Render(section.title))
		for _, row := range section.rows {
			lines = append(lines, "  "+styleSelected.Render(pad(row.keys, width))+"  "+row.what)
		}
	}
	return lines
}

func (m tuiModel) handleHelpKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case keyEscape, "q", "?", keyEnter, keyInterrupt:
		m.help = helpModal{}
		return m, nil
	case keyUp, "k":
		m.help.scroll = max(m.help.scroll-1, 0)
		return m, nil
	case keyDown, "j":
		_, height := m.modalViewportSize()
		m.help.scroll = max(min(m.help.scroll+1, len(helpLines())-height), 0)
		return m, nil
	}
	return m, nil
}

func (m tuiModel) helpModalView() string {
	width, height := m.modalViewportSize()
	lines := helpLines()
	end := min(m.help.scroll+height, len(lines))
	shown := lines[min(m.help.scroll, len(lines)):end]

	var b strings.Builder
	b.WriteString(clip(styleHeader.Render("macswitcher tui - keys"), width) + "\n")
	b.WriteString(styleDim.Render(strings.Repeat("─", width)) + "\n")
	for _, line := range shown {
		b.WriteString(clip(line, width) + "\n")
	}
	hint := "↑/↓ scroll  esc close"
	if end < len(lines) {
		hint = "↑/↓ scroll (more below)  esc close"
	}
	b.WriteString(clip(styleDim.Render(hint), width))
	return centeredBox(m, b.String(), width)
}
