package app

import (
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// The chooser is the step `D` and `C` open before the editor: a list of
// everything there is to edit, rather than only whatever the cursor or the
// runtime state happens to point at.
//
// `D` used to edit the selected row and `C` the active context, which made the
// two keys mean "edit this one" - and left no way at all to reach a context
// you are not currently in, or to add a daemon that has no row yet because it
// does not exist. Both are things you want precisely when the config is wrong:
// fixing the office context from home is the normal case, not the exception.
//
// It is deliberately a separate step rather than a filter inside the editor.
// Choosing what to edit and editing it are different questions, and a form
// that could silently retarget itself is a form that overwrites the wrong
// entry.

// chooserKind says what the chooser is listing, which decides what enter does.
type chooserKind int

const (
	chooserDaemons chooserKind = iota
	chooserContexts
)

// chooserNewEntry is the sentinel row for "add one". Not a name anything can
// collide with: a real key cannot contain a space.
const chooserNewEntry = "+ new"

type chooserModal struct {
	open    bool
	kind    chooserKind
	entries []chooserEntry
	cursor  int
	scroll  int
}

// chooserEntry is one line: the key to edit plus the one-line summary that
// makes it recognisable without opening it.
type chooserEntry struct {
	name string
	// summary is what the entry is, at a glance - a daemon's label or the
	// verbs it can do, a context's proxy mode. Without it the list is a column
	// of names and picking the right one means opening several.
	summary string
	// current marks the active context, which is worth seeing: it is the one
	// whose edits take effect on the next switch rather than eventually.
	current bool
	// isNew marks the sentinel row.
	isNew bool
}

// openDaemonChooser lists every daemons: entry, configured or not, plus a row
// for adding one.
//
// Every entry, including the ones the main list hides: an entry with nothing
// filled in is exactly the one you came here to fill in, so hiding it from the
// editor as well would make it unreachable.
func (m tuiModel) openDaemonChooser() (tea.Model, tea.Cmd) {
	names := make([]string, 0, len(m.cfg.Daemons))
	for name := range m.cfg.Daemons {
		names = append(names, name)
	}
	sort.Strings(names)

	entries := make([]chooserEntry, 0, len(names)+1)
	for _, name := range names {
		entries = append(entries, chooserEntry{name: name, summary: daemonSummary(m.cfg.Daemons[name])})
	}
	entries = append(entries, chooserEntry{name: chooserNewEntry, summary: "add a daemon", isNew: true})

	m.chooser = chooserModal{open: true, kind: chooserDaemons, entries: entries}
	m.chooser.cursor = chooserIndexOf(entries, m.selectedDaemonKey())
	return m, nil
}

// selectedDaemonKey is the daemons: key behind the cursor in the main list, so
// the chooser opens on the row you were already looking at.
func (m tuiModel) selectedDaemonKey() string {
	if m.cursor >= len(m.rows) {
		return ""
	}
	row := m.rows[m.cursor]
	if row.configKey != "" {
		return row.configKey
	}
	return row.name
}

// daemonSummary describes an entry in one line.
func daemonSummary(cfg DaemonConfig) string {
	if label := strings.TrimSpace(cfg.Label); label != "" {
		summary := label
		if normalizeDaemonScope(cfg.Scope) == daemonScopeSystem {
			summary += " [system]"
		}
		if normalizeControl(cfg.Control) == controlProcess {
			summary += " [process]"
		}
		return summary
	}
	if verbs := configuredVerbs(cfg); len(verbs) > 0 {
		return "no launchd job (" + strings.Join(verbs, "/") + ")"
	}
	if strings.TrimSpace(cfg.StatusCommand) != "" || strings.TrimSpace(cfg.RunningCommand) != "" {
		return "status only"
	}
	// Reachable here and nowhere else - the main list hides these.
	return "empty - nothing to show or do yet"
}

// openContextChooser lists every context, not just the active one.
func (m tuiModel) openContextChooser() (tea.Model, tea.Cmd) {
	names := make([]string, 0, len(m.cfg.Contexts))
	for name := range m.cfg.Contexts {
		names = append(names, name)
	}
	sort.Strings(names)

	entries := make([]chooserEntry, 0, len(names)+1)
	for _, name := range names {
		entries = append(entries, chooserEntry{
			name:    name,
			summary: contextSummary(m.cfg.Contexts[name]),
			current: name == m.cfg.CurrentContext,
		})
	}
	entries = append(entries, chooserEntry{name: chooserNewEntry, summary: "add a context", isNew: true})

	m.chooser = chooserModal{open: true, kind: chooserContexts, entries: entries}
	m.chooser.cursor = chooserIndexOf(entries, m.cfg.CurrentContext)
	return m, nil
}

// contextSummary is a context in one line: the proxy path it sets up, and
// whether it brings a tunnel with it.
func contextSummary(ctx SwitchContext) string {
	mode := strings.TrimSpace(ctx.ProxyMode)
	if mode == "" {
		mode = "(no proxy_mode)"
	}
	summary := "proxy " + mode
	if isForwardProxyMode(mode) && ctx.ForwarderProxy != nil {
		summary += " -> " + ctx.ForwarderProxy.ProxyServer
	}
	if len(ctx.Apps.Stop) > 0 {
		summary += ", stops " + strings.Join(ctx.Apps.Stop, "/")
	}
	if len(ctx.Apps.Start) > 0 {
		summary += ", starts " + strings.Join(ctx.Apps.Start, "/")
	}
	return summary
}

// chooserIndexOf finds name, defaulting to the first row.
func chooserIndexOf(entries []chooserEntry, name string) int {
	for i, entry := range entries {
		if entry.name == name {
			return i
		}
	}
	return 0
}

func (m tuiModel) handleChooserKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case keyEscape, keyInterrupt, "q":
		m.chooser = chooserModal{}
		return m, nil
	case keyUp, "k":
		m.chooser.cursor = max(m.chooser.cursor-1, 0)
		m.chooser.ensureVisible(m.chooserVisibleRows())
		return m, nil
	case keyDown, "j":
		m.chooser.cursor = min(m.chooser.cursor+1, len(m.chooser.entries)-1)
		m.chooser.ensureVisible(m.chooserVisibleRows())
		return m, nil
	case keyEnter:
		return m.openChosenEditor()
	}
	return m, nil
}

// openChosenEditor closes the chooser and opens the editor for the picked
// entry, or for a new one.
func (m tuiModel) openChosenEditor() (tea.Model, tea.Cmd) {
	if m.chooser.cursor >= len(m.chooser.entries) {
		return m, nil
	}
	entry := m.chooser.entries[m.chooser.cursor]
	kind := m.chooser.kind
	m.chooser = chooserModal{}

	name := entry.name
	if entry.isNew {
		name = ""
	}
	if kind == chooserDaemons {
		return m.openDaemonEditor(name)
	}
	return m.openContextEditor(name)
}

func (c *chooserModal) ensureVisible(visible int) {
	if c.cursor < c.scroll {
		c.scroll = c.cursor
	}
	if c.cursor >= c.scroll+visible {
		c.scroll = c.cursor - visible + 1
	}
	c.scroll = max(min(c.scroll, max(len(c.entries)-visible, 0)), 0)
}

func (m tuiModel) chooserVisibleRows() int {
	_, height := m.modalViewportSize()
	return max(height-1, 1)
}

func (m tuiModel) chooserModalView() string {
	width, _ := m.modalViewportSize()
	title := "edit which daemon?"
	if m.chooser.kind == chooserContexts {
		title = "edit which context?"
	}
	nameWidth := 0
	for _, entry := range m.chooser.entries {
		nameWidth = max(nameWidth, len(entry.name))
	}

	var b strings.Builder
	b.WriteString(clip(styleHeader.Render(title), width) + "\n")
	b.WriteString(styleDim.Render(strings.Repeat("─", width)) + "\n")

	visible := m.chooserVisibleRows()
	end := min(m.chooser.scroll+visible, len(m.chooser.entries))
	for i := m.chooser.scroll; i < end; i++ {
		entry := m.chooser.entries[i]
		marker := "  "
		if i == m.chooser.cursor {
			marker = "> "
		}
		name := pad(entry.name, nameWidth)
		line := marker + name + "  " + styleDim.Render(entry.summary)
		if entry.current {
			line = marker + name + "  " + styleDim.Render(entry.summary+"  (current)")
		}
		if i == m.chooser.cursor {
			line = styleSelected.Render(marker+name) + "  " + styleDim.Render(entry.summary)
		}
		b.WriteString(clip(line, width) + "\n")
	}

	b.WriteString(clip(styleDim.Render("↑/↓ select  enter edit  esc cancel"), width))
	return centeredBox(m, b.String(), width)
}
