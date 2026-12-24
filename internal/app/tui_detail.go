package app

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
)

// detailModal shows one row's full gathered detail on demand. The list used
// to print these lines unconditionally under every row, which is what made
// it overflow the terminal with more than a handful of daemons configured;
// now a row contributes exactly one line to the list, and enter opens this
// instead.
type detailModal struct {
	open     bool
	rowName  string
	viewport viewport.Model
}

func (d *detailModal) setSize(width, height int) {
	d.viewport.Width = width
	d.viewport.Height = height
}

// openDetailModal shows the selected row's summary plus whatever gatherExtra
// last reported for it (the last tick's or refresh's result - opening the
// modal does not itself re-run the check).
func (m tuiModel) openDetailModal() (tea.Model, tea.Cmd) {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return m, nil
	}
	row := m.rows[m.cursor]
	width, height := m.modalViewportSize()
	vp := viewport.New(width, height)
	vp.SetContent(detailContent(row))
	m.detail = detailModal{open: true, rowName: row.name, viewport: vp}
	return m, nil
}

// detailContent renders one row's summary line, its label/scope/config key,
// and its gathered extra detail - everything the list used to print inline.
func detailContent(row daemonRow) string {
	lines := []string{renderRowSummary(row, 0, 0)}
	if strings.TrimSpace(row.label) != "" {
		lines = append(lines, fmt.Sprintf("label: %s  scope: %s", row.label, normalizeDaemonScope(row.scope)))
	}
	if row.configKey != "" {
		lines = append(lines, "config: daemons."+row.configKey)
	}
	lines = append(lines, "")
	if len(row.extra) == 0 {
		lines = append(lines, styleDim.Render("(no additional detail)"))
	} else {
		lines = append(lines, row.extra...)
	}
	return strings.Join(lines, "\n")
}

func (m tuiModel) handleDetailKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case keyEscape, "q", keyEnter, keyInterrupt:
		m.detail = detailModal{}
		return m, nil
	}
	var cmd tea.Cmd
	m.detail.viewport, cmd = m.detail.viewport.Update(msg)
	return m, cmd
}
