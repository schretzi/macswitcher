package app

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

var (
	styleSelected = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("212"))
	styleDim      = lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	styleRunning  = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	styleStopped  = lipgloss.NewStyle().Foreground(lipgloss.Color("227"))
	styleMissing  = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
	styleError    = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
	styleHeader   = lipgloss.NewStyle().Bold(true)
	styleBox      = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("240")).
			Padding(0, 1)
	styleTabActive  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("212"))
	styleFollowOn   = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	styleCurrentCtx = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("42"))
	// Deliberately not every binding: there are more than thirty across the
	// modals now, and a strip that wraps is a strip nobody reads. ? has the
	// full list, grouped and with what each key actually does.
	listKeyHints     = "↑/↓ select  enter details  l logs  s/h/R start/halt/restart  S switch  D daemon  C context  r refresh  ? keys  q quit"
	detailKeyHints   = "↑/↓ scroll  enter/esc close"
	logKeyHintFormat = "↑/↓ scroll  pgup/pgdn page  tab switch  f follow (%s)  r reload  esc close"
	// switchPickKeyHints and the two below are the three phases of the S
	// modal: choosing, running (no key does anything), and finished.
	switchPickKeyHints = "↑/↓ select  enter switch  esc cancel"
	switchRunKeyHints  = "switching… keys are ignored until it finishes"
	switchDoneKeyHints = "↑/↓ scroll  enter/esc close"
)

const (
	// defaultTermWidth and defaultTermHeight stand in until the first
	// tea.WindowSizeMsg arrives, which is after the very first render.
	defaultTermWidth  = 100
	defaultTermHeight = 30
	// boxHorizontalChrome is what styleBox costs around its text: one border
	// cell plus one padding cell on each side.
	boxHorizontalChrome = 4
	// boxPadding is the horizontal padding alone. lipgloss's Width() counts
	// padding but not the border, so a box whose text must be n columns wide
	// is given Width(n + boxPadding).
	boxPadding    = 2
	minInnerWidth = 24
	// maxModalWidth keeps log lines readable on a very wide terminal rather
	// than stretching the modal edge to edge.
	maxModalWidth = 160
	minModalWidth = 40
	// modalChromeLines is every row of the modal that is not log text: the
	// two border rows, the title, the tab row, the rule under it and the key
	// hints, plus one spare so the centred box never has to fill the
	// terminal's last line exactly.
	modalChromeLines  = 7
	minViewportHeight = 3
	// listBoxVerticalChrome is the box's own top and bottom border rows.
	listBoxVerticalChrome = 2
	// listChromeAboveRows is everything inside the box above the first row:
	// the title, the tuiHeaderLineCount header lines, the ═ separator
	// under them, and one line always reserved for the scroll indicator so
	// the box doesn't resize by a line when the list starts or stops being
	// truncated.
	listChromeAboveRows = 1 + tuiHeaderLineCount + 1 + 1
	// listChromeBelowBox is the key-hints line and the message line, both
	// rendered outside the box; the message line is reserved even when
	// m.message is empty so toggling it doesn't reflow the row count.
	listChromeBelowBox = 2
)

// followOff is the log viewer's follow toggle, not a proxy state - it only
// happens to share the word with ProxyModeOff.
const followOff = "off"

func (m tuiModel) View() string {
	if m.quitting {
		return ""
	}
	if m.help.open {
		return m.helpModalView()
	}
	if m.form.open {
		return m.formModalView()
	}
	if m.chooser.open {
		return m.chooserModalView()
	}
	if m.switcher.open {
		return m.switchModalView()
	}
	if m.logs.open {
		return m.logModalView()
	}
	if m.detail.open {
		return m.detailModalView()
	}
	return m.listView()
}

// termWidth and termHeight report the terminal size, falling back to sane
// defaults for the first frame, which bubbletea renders before it delivers
// the initial tea.WindowSizeMsg.
func (m tuiModel) termWidth() int {
	if m.width > 0 {
		return m.width
	}
	return defaultTermWidth
}

func (m tuiModel) termHeight() int {
	if m.height > 0 {
		return m.height
	}
	return defaultTermHeight
}

// listInnerWidth is the width available for content inside the bordered box.
func (m tuiModel) listInnerWidth() int {
	return max(m.termWidth()-boxHorizontalChrome, minInnerWidth)
}

// columnWidths sizes the name and label columns from the rows themselves, so
// they line up whatever labels the operator has configured.
//
// The label column is measured from rowLabelCell, not from row.label: the cell
// also carries the "[system]" tag, and measuring the bare label while
// rendering the tagged one is what pushed every system-scoped row nine columns
// to the right of all the others.
func (m tuiModel) columnWidths() (name, label int) {
	for _, row := range m.rows {
		name = max(name, lipgloss.Width(row.name))
		label = max(label, lipgloss.Width(rowLabelCell(row)))
	}
	return name, label
}

// rowLabelCell is the second column: what launchd knows this row as.
//
// One function, used by both the width calculation and the renderer, because
// they have to agree by construction. They did not: the renderer prepended
// "[system] " to a label the measurement had never seen, and separately
// skipped this column altogether for a row without a label - so three of
// fourteen rows started their state column somewhere else.
func rowLabelCell(row daemonRow) string {
	label := strings.TrimSpace(row.label)
	if label == "" {
		// Not a launchd job at all. The column still gets its cell, so the
		// state lands in the same place as everywhere else.
		return "no launchd job"
	}
	if normalizeDaemonScope(row.scope) == daemonScopeSystem {
		return "[system] " + label
	}
	return label
}

func (m tuiModel) listView() string {
	inner := m.listInnerWidth()
	nameWidth, labelWidth := m.columnWidths()

	var b strings.Builder
	b.WriteString(clip(styleHeader.Render("macswitcher tui"), inner) + "\n")
	for _, line := range m.headerLines {
		b.WriteString(clip(styleDim.Render(line), inner) + "\n")
	}
	b.WriteString(styleDim.Render(strings.Repeat("═", inner)) + "\n")

	visible := m.visibleRowCount()
	offset := min(m.listOffset, max(len(m.rows)-visible, 0))
	end := min(offset+visible, len(m.rows))
	for i := offset; i < end; i++ {
		row := m.rows[i]
		if i > offset {
			b.WriteString(styleDim.Render(strings.Repeat("─", inner)) + "\n")
		}
		cursor := "  "
		if i == m.cursor {
			cursor = "> "
		}
		line := cursor + renderRowSummary(row, nameWidth, labelWidth)
		if i == m.cursor {
			line = styleSelected.Render(line)
		}
		b.WriteString(clip(line, inner) + "\n")
	}

	scrollIndicator := ""
	if end-offset < len(m.rows) {
		scrollIndicator = fmt.Sprintf("(%d-%d of %d, ↑/↓ to scroll)", offset+1, end, len(m.rows))
	}
	b.WriteString(clip(styleDim.Render(scrollIndicator), inner))

	out := styleBox.Width(inner + boxPadding).Render(strings.TrimRight(b.String(), "\n"))
	message := m.message
	if m.messageIsErr {
		message = styleError.Render(message)
	}
	out += "\n" + clip(message, m.termWidth())
	return out + "\n" + clip(styleDim.Render(listKeyHints), m.termWidth())
}

// visibleRowCount is how many daemon rows fit between the header and the
// bottom of the terminal. Rows after the first each cost two lines (the row
// plus the separator above it), hence the (n+1)/2 to invert that into a
// count.
func (m tuiModel) visibleRowCount() int {
	avail := m.termHeight() - listBoxVerticalChrome - listChromeAboveRows - listChromeBelowBox
	visible := (avail + 1) / 2
	return min(max(visible, 1), max(len(m.rows), 1))
}

// ensureCursorVisible scrolls the list just enough to keep m.cursor inside
// the visible window, called after every cursor move and after a resize
// that may have shrunk visibleRowCount below where the cursor sits.
func (m *tuiModel) ensureCursorVisible() {
	visible := m.visibleRowCount()
	if m.cursor < m.listOffset {
		m.listOffset = m.cursor
	}
	if m.cursor >= m.listOffset+visible {
		m.listOffset = m.cursor - visible + 1
	}
	m.listOffset = min(m.listOffset, max(len(m.rows)-visible, 0))
	m.listOffset = max(m.listOffset, 0)
}

// renderRowSummary is one list line: name, what launchd calls it, and what it
// is doing. Three columns, and every row fills all three.
func renderRowSummary(row daemonRow, nameWidth, labelWidth int) string {
	name := pad(row.name, nameWidth) + "  "
	// Padded before it is styled: pad measures display width, and measuring a
	// string that already carries escape sequences would count them.
	labelCell := pad(rowLabelCell(row), labelWidth) + "  "
	if strings.TrimSpace(row.label) == "" {
		return name + styleDim.Render(labelCell) + renderProbedState(row)
	}
	return name + labelCell + renderLaunchdState(row.status)
}

// renderLaunchdState is the third column for a row launchd knows about.
func renderLaunchdState(status daemonStatus) string {
	switch {
	case status.Err != nil:
		return styleMissing.Render(status.Err.Error())
	case !status.Installed:
		// The label is already in the column to the left; repeating it here
		// was what made this the longest cell in the table.
		return styleMissing.Render("not installed")
	case status.Running:
		uptime := "unknown uptime"
		if !status.StartedAt.IsZero() {
			uptime = "up " + time.Since(status.StartedAt).Round(time.Second).String()
		}
		return styleRunning.Render(fmt.Sprintf("running pid=%d %s runs=%d", status.PID, uptime, status.Runs))
	case status.Loaded:
		return styleStopped.Render(fmt.Sprintf("loaded, not running (last exit=%d)", status.LastExitCode))
	default:
		return styleDim.Render("stopped")
	}
}

// renderProbedState is the third column for a label-less entry: what its
// running_command reported.
//
// Deliberately not dressed up as launchd state. A probe answers one bit; there
// is no pid, no uptime and no runs counter behind it, and showing those
// columns anyway would invent three numbers. Without a running_command the
// honest answer is that nobody asked - and saying which field would change
// that is more use than a blank.
func renderProbedState(row daemonRow) string {
	if !row.status.Probed {
		return styleDim.Render("unknown (set running_command)")
	}
	if row.status.Running {
		return styleRunning.Render("running")
	}
	return styleStopped.Render("stopped")
}

// configuredVerbs lists the actions a label-less entry can actually perform,
// in the order the keymap presents them. It is what the list shows instead of
// launchd state for such a row, because "no launchd job" alone leaves the
// obvious next question - so what CAN I do with it - unanswered.
func configuredVerbs(cfg DaemonConfig) []string {
	var verbs []string
	for _, verb := range []string{actionStart, actionStop, actionRestart, actionReload} {
		if len(cfg.command(verb)) > 0 {
			verbs = append(verbs, verb)
		}
	}
	return verbs
}

// clip trims a rendered line to width columns. lipgloss does the trimming so
// that a cut lands between cells rather than inside an escape sequence.
func clip(s string, width int) string {
	return lipgloss.NewStyle().MaxWidth(width).Render(s)
}

// pad right-pads s to width display columns, leaving anything already wider
// untouched: a column is a floor, not a ceiling, and clip enforces the frame.
func pad(s string, width int) string {
	if gap := width - lipgloss.Width(s); gap > 0 {
		return s + strings.Repeat(" ", gap)
	}
	return s
}

// modalViewportSize is the width and height available to the content inside a
// modal box.
func (m tuiModel) modalViewportSize() (width, height int) {
	width = min(max(m.termWidth()-boxHorizontalChrome, minModalWidth), maxModalWidth)
	height = m.termHeight() - modalChromeLines
	return width, max(height, minViewportHeight)
}

func (m tuiModel) logModalView() string {
	width, _ := m.modalViewportSize()

	var b strings.Builder
	b.WriteString(clip(styleHeader.Render(m.logs.rowName+" logs"), width) + "\n")
	b.WriteString(clip(m.renderLogTabs(), width) + "\n")
	b.WriteString(styleDim.Render(strings.Repeat("─", width)) + "\n")

	switch {
	case m.logs.note != "":
		b.WriteString(clip(styleMissing.Render(m.logs.note), width))
	case m.logs.loadErr != nil:
		b.WriteString(clip(styleMissing.Render(m.logs.loadErr.Error()), width))
	default:
		b.WriteString(m.logs.viewport.View())
	}

	followState := followOff
	if m.logs.follow {
		followState = styleFollowOn.Render("on")
	}
	b.WriteString("\n" + clip(styleDim.Render(fmt.Sprintf(logKeyHintFormat, followState)), width))
	return centeredBox(m, b.String(), width)
}

// detailModalView renders the enter-key modal: one row's summary plus its
// last-gathered extra detail, scrollable since some daemons report quite a few
// lines.
func (m tuiModel) detailModalView() string {
	width, _ := m.modalViewportSize()

	var b strings.Builder
	b.WriteString(clip(styleHeader.Render(m.detail.rowName+" detail"), width) + "\n")
	b.WriteString(styleDim.Render(strings.Repeat("─", width)) + "\n")
	b.WriteString(m.detail.viewport.View())
	b.WriteString("\n" + clip(styleDim.Render(detailKeyHints), width))
	return centeredBox(m, b.String(), width)
}

// renderLogTabs shows which of the daemon's log files is on screen, and the
// path it resolved to, so an empty view is distinguishable from a wrong file.
func (m tuiModel) renderLogTabs() string {
	if len(m.logs.sources) == 0 {
		return styleDim.Render("no log file")
	}
	tabs := make([]string, 0, len(m.logs.sources))
	for i, src := range m.logs.sources {
		if i == m.logs.active {
			tabs = append(tabs, styleTabActive.Render("["+src.kind.String()+"]"))
			continue
		}
		tabs = append(tabs, styleDim.Render(" "+src.kind.String()+" "))
	}
	line := strings.Join(tabs, " ")
	if src, ok := m.logs.source(); ok {
		line += "  " + styleDim.Render(src.path)
	}
	return line
}

// switchModalView renders the S modal in whichever of its three phases it is
// in: the context picker, or the switch output while it runs and once it has
// finished.
func (m tuiModel) switchModalView() string {
	width, _ := m.modalViewportSize()

	var b strings.Builder
	title := "switch context"
	if m.switcher.phase != switchPhasePick {
		title += " → " + m.switcher.selected
	}
	b.WriteString(clip(styleHeader.Render(title), width) + "\n")
	b.WriteString(styleDim.Render(strings.Repeat("─", width)) + "\n")

	hints := switchDoneKeyHints
	switch m.switcher.phase {
	case switchPhasePick:
		hints = switchPickKeyHints
		b.WriteString(m.switchPickBody(width))
	case switchPhaseRun:
		hints = switchRunKeyHints
		b.WriteString(m.switcher.viewport.View())
	case switchPhaseDone:
		b.WriteString(m.switcher.viewport.View())
	}

	b.WriteString("\n" + clip(styleDim.Render(hints), width))
	return centeredBox(m, b.String(), width)
}

// switchPickBody lists the configured contexts. The cursor row and the active
// context are styled differently rather than one winning over the other, so
// "where am I" stays readable once the cursor has moved away.
func (m tuiModel) switchPickBody(width int) string {
	var b strings.Builder
	for i, name := range m.switcher.contexts {
		cursor := "  "
		if i == m.switcher.cursor {
			cursor = "> "
		}
		line := cursor + name
		if name == m.switcher.current {
			line += "  (current)"
		}
		switch {
		case i == m.switcher.cursor:
			line = styleSelected.Render(line)
		case name == m.switcher.current:
			line = styleCurrentCtx.Render(line)
		}
		b.WriteString(clip(line, width) + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// centeredBox is the frame every modal shares. Extracted once the fifth
// modal appeared and the same three lines had been copied four times.
func centeredBox(m tuiModel, body string, width int) string {
	box := styleBox.Width(width + boxPadding).Render(body)
	return lipgloss.Place(m.termWidth(), m.termHeight(), lipgloss.Center, lipgloss.Center, box)
}

// formVisibleFields is how many form rows fit. Each field costs two lines, its
// key/value line and the dim help line under it, which is what makes the help
// affordable at all: it is the difference between a form you can fill in and
// one you have to read the docs for.
func (m tuiModel) formVisibleFields() int {
	_, height := m.modalViewportSize()
	return max((height-1)/2, 1)
}

func (m tuiModel) formModalView() string {
	if m.form.picker.open {
		return m.formPickerView()
	}
	width, _ := m.modalViewportSize()
	visible := m.formVisibleFields()
	keyWidth := 0
	for _, field := range m.form.fields {
		keyWidth = max(keyWidth, lipgloss.Width(field.key))
	}

	var b strings.Builder
	b.WriteString(clip(styleHeader.Render("edit "+m.form.title), width) + "\n")
	b.WriteString(styleDim.Render(strings.Repeat("─", width)) + "\n")

	end := min(m.form.scroll+visible, len(m.form.fields))
	for i := m.form.scroll; i < end; i++ {
		field := m.form.fields[i]
		marker := "  "
		if i == m.form.cursor {
			marker = "> "
		}
		value := field.displayValue()
		if m.form.editing && i == m.form.cursor {
			value = m.form.input.View()
		} else if strings.TrimSpace(value) == "" {
			value = styleDim.Render(formEmptyValue(field))
		}
		line := marker + pad(field.key, keyWidth) + "  " + value
		if i == m.form.cursor {
			line = styleSelected.Render(marker+pad(field.key, keyWidth)) + "  " + value
		}
		b.WriteString(clip(line, width) + "\n")
		help := field.help
		if i != m.form.cursor {
			help = ""
		}
		b.WriteString(clip(styleDim.Render("    "+help), width) + "\n")
	}

	if end < len(m.form.fields) || m.form.scroll > 0 {
		b.WriteString(clip(styleDim.Render(fmt.Sprintf("(%d-%d of %d)",
			m.form.scroll+1, end, len(m.form.fields))), width) + "\n")
	}
	b.WriteString(clip(m.formHints(), width))
	return centeredBox(m, b.String(), width)
}

// formEmptyValue is the placeholder for a field with nothing in it, and it
// carries the rule: an empty optional field writes no key at all.
func formEmptyValue(field formField) string {
	if field.optional {
		return "(unset - no key written)"
	}
	return "(required)"
}

func (m tuiModel) formHints() string {
	if m.form.err != "" {
		return styleError.Render(m.form.err)
	}
	if m.form.editing {
		return styleDim.Render("enter accept  esc cancel")
	}
	return styleDim.Render("↑/↓ field  enter edit  x clear  ctrl+s save  esc cancel  ? keys")
}

// formPickerView is the dropdown: a closed set of choices, or the daemons that
// can perform one verb. Shown rather than remembered - which is the whole
// reason a context can no longer name a daemon that cannot do what is asked.
func (m tuiModel) formPickerView() string {
	width, height := m.modalViewportSize()
	picker := m.form.picker
	field := m.form.fields[picker.field]

	var b strings.Builder
	b.WriteString(clip(styleHeader.Render(field.key), width) + "\n")
	b.WriteString(styleDim.Render(strings.Repeat("─", width)) + "\n")

	if len(picker.options) == 0 {
		b.WriteString(clip(styleMissing.Render(formPickerEmptyNote(field)), width) + "\n")
	}
	for i, option := range picker.options {
		if i >= height-2 {
			break
		}
		marker := "  "
		if i == picker.cursor {
			marker = "> "
		}
		box := ""
		if picker.multi {
			box = "[ ] "
			if picker.picked[option] {
				box = "[x] "
			}
		}
		shown := option
		if shown == "" {
			shown = "(unset)"
		}
		line := marker + box + shown
		if i == picker.cursor {
			line = styleSelected.Render(line)
		}
		b.WriteString(clip(line, width) + "\n")
	}

	hints := "↑/↓ select  enter accept  esc cancel"
	if picker.multi {
		hints = "↑/↓ select  space toggle  enter accept  esc cancel"
	}
	b.WriteString(clip(styleDim.Render(hints), width))
	return centeredBox(m, b.String(), width)
}

// formPickerEmptyNote explains an empty daemon list, which is otherwise a
// dead end: the answer is always that no configured daemon can do this.
func formPickerEmptyNote(field formField) string {
	verb := strings.TrimPrefix(field.key, "apps.")
	return "no configured daemon can " + verb +
		" - give one a label, or a " + verb + ": command, under daemons:"
}
