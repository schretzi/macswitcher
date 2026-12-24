package app

import (
	"maps"
	"sort"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

// A form is the shared machinery behind both config editors: `D` for a daemon
// and `C` for a context. One implementation, because the two differ only in
// which fields they declare - the navigating, editing, picking and
// "is this field empty" logic is identical, and two copies of it would drift.
//
// Three field kinds cover everything in the config:
//
//   - fieldText for a scalar, and for a list rendered as comma-separated
//     values. A list is NOT given its own editor: resolvers and upstreams are
//     two or three addresses, and a sub-editor for appending one costs more
//     keystrokes than typing the line.
//   - fieldChoice for a closed set (proxy_mode, scope, control). Picked from a
//     list rather than typed, which is the point: `config validate` used to be
//     where you found out "forwrad" was not a proxy mode.
//   - fieldPick for a set of daemon names, multi-select, offered from the
//     daemons that exist AND can perform the verb in question. A context can
//     then only ever name something actionable - which is the other half of
//     the same guarantee.

type fieldKind int

const (
	fieldText fieldKind = iota
	fieldChoice
	fieldPick
)

// formField is one editable line.
type formField struct {
	// key is the config key this writes, dotted for nested ones
	// ("dns.check_host"). Shown in the editor so the file and the form can be
	// read against each other.
	key   string
	help  string
	kind  fieldKind
	value string
	// choices are the options for fieldChoice, and the candidates for
	// fieldPick. For a choice the empty string is prepended when the field is
	// optional, so "unset" is reachable.
	choices []string
	// picked is the selection for fieldPick, in the order the candidates are
	// offered, so the written config does not reshuffle on every save.
	picked map[string]bool
	// list marks a fieldText whose value is a comma-separated list, which
	// changes only how it is parsed back out.
	list bool
	// optional fields may be left empty; a required one blocks the save and
	// says so. Nothing is written for an empty optional field - that is the
	// "leere Teile bleiben weg" rule, and it is what keeps a generated config
	// from filling up with keys nobody set.
	optional bool
}

// displayValue is what the form shows for this field.
func (f formField) displayValue() string {
	switch f.kind {
	case fieldPick:
		chosen := f.pickedList()
		if len(chosen) == 0 {
			return ""
		}
		return strings.Join(chosen, ", ")
	default:
		return f.value
	}
}

// pickedList is the selected candidates in candidate order.
func (f formField) pickedList() []string {
	out := make([]string, 0, len(f.picked))
	for _, candidate := range f.choices {
		if f.picked[candidate] {
			out = append(out, candidate)
		}
	}
	return out
}

// listValues splits a comma-separated fieldText into its entries, dropping
// blanks so a trailing comma is not an empty resolver.
func (f formField) listValues() []string {
	var out []string
	for part := range strings.SplitSeq(f.value, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// formModal is one open editor.
type formModal struct {
	open bool
	// title names what is being edited, e.g. `daemon "ollama"`.
	title string
	// subject is the entity's own name, which for a new daemon is itself one
	// of the things being entered.
	subject string
	fields  []formField
	cursor  int
	// editing is the inline text editor, active while a fieldText is open.
	editing bool
	input   textinput.Model
	// picker is the sub-list for fieldChoice and fieldPick. Open on top of the
	// form, closed by esc.
	picker formPicker
	// save is called with the finished fields; it writes the config and
	// returns a message for the status line.
	save func(fields []formField) (string, error)
	// err is a validation or save failure, shown in place of the hints.
	err string
	// scroll is the first field shown, for a form taller than the terminal.
	scroll int
}

// formPicker is the list that opens on a choice or a multi-select field. It
// is the "dropdown": the candidates are shown, not remembered.
type formPicker struct {
	open bool
	// field is the index into formModal.fields that this picker is editing.
	field   int
	multi   bool
	options []string
	cursor  int
	// picked is the working selection for a multi picker, copied in on open
	// so esc can discard it.
	picked map[string]bool
}

// openForm starts an editor. The caller supplies the fields and the save
// function; everything else is shared.
func (m tuiModel) openForm(title, subject string, fields []formField, save func([]formField) (string, error)) tuiModel {
	input := textinput.New()
	input.Prompt = ""
	m.form = formModal{
		open:    true,
		title:   title,
		subject: subject,
		fields:  fields,
		save:    save,
		input:   input,
	}
	return m
}

func (m tuiModel) handleFormKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case m.form.picker.open:
		return m.handleFormPickerKey(msg)
	case m.form.editing:
		return m.handleFormEditKey(msg)
	default:
		return m.handleFormNavKey(msg)
	}
}

func (m tuiModel) handleFormNavKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case keyEscape, keyInterrupt:
		m.form = formModal{}
		return m, nil
	case keyUp, "k":
		m.form.cursor = max(m.form.cursor-1, 0)
		m.form.ensureVisible(m.formVisibleFields())
		return m, nil
	case keyDown, "j":
		m.form.cursor = min(m.form.cursor+1, len(m.form.fields)-1)
		m.form.ensureVisible(m.formVisibleFields())
		return m, nil
	case keyEnter:
		return m.openFormField()
	case "x":
		// Clearing has to be reachable without retyping: an optional field
		// that was set and should not be is otherwise impossible to empty
		// through a text editor that starts from its current value.
		return m.clearFormField()
	case "ctrl+s":
		return m.saveForm()
	}
	return m, nil
}

// openFormField enters whichever editor the selected field wants.
func (m tuiModel) openFormField() (tea.Model, tea.Cmd) {
	if m.form.cursor >= len(m.form.fields) {
		return m, nil
	}
	field := m.form.fields[m.form.cursor]
	switch field.kind {
	case fieldText:
		m.form.editing = true
		m.form.input.SetValue(field.value)
		m.form.input.CursorEnd()
		m.form.input.Focus()
		return m, textinput.Blink
	case fieldChoice, fieldPick:
		picked := make(map[string]bool, len(field.picked))
		maps.Copy(picked, field.picked)
		cursor := 0
		if field.kind == fieldChoice {
			for i, option := range field.choices {
				if option == field.value {
					cursor = i
					break
				}
			}
		}
		m.form.picker = formPicker{
			open:    true,
			field:   m.form.cursor,
			multi:   field.kind == fieldPick,
			options: field.choices,
			cursor:  cursor,
			picked:  picked,
		}
		return m, nil
	}
	return m, nil
}

func (m tuiModel) clearFormField() (tea.Model, tea.Cmd) {
	if m.form.cursor >= len(m.form.fields) {
		return m, nil
	}
	field := &m.form.fields[m.form.cursor]
	field.value = ""
	field.picked = map[string]bool{}
	m.form.err = ""
	return m, nil
}

func (m tuiModel) handleFormEditKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case keyEnter:
		m.form.fields[m.form.cursor].value = strings.TrimSpace(m.form.input.Value())
		m.form.editing = false
		m.form.input.Blur()
		m.form.err = ""
		return m, nil
	case keyEscape:
		m.form.editing = false
		m.form.input.Blur()
		return m, nil
	}
	var cmd tea.Cmd
	m.form.input, cmd = m.form.input.Update(msg)
	return m, cmd
}

func (m tuiModel) handleFormPickerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	picker := &m.form.picker
	switch msg.String() {
	case keyEscape, keyInterrupt:
		m.form.picker = formPicker{}
		return m, nil
	case keyUp, "k":
		picker.cursor = max(picker.cursor-1, 0)
		return m, nil
	case keyDown, "j":
		picker.cursor = min(picker.cursor+1, len(picker.options)-1)
		return m, nil
	case " ":
		if picker.multi && picker.cursor < len(picker.options) {
			option := picker.options[picker.cursor]
			picker.picked[option] = !picker.picked[option]
		}
		return m, nil
	case keyEnter:
		field := &m.form.fields[picker.field]
		if picker.multi {
			field.picked = picker.picked
		} else if picker.cursor < len(picker.options) {
			field.value = picker.options[picker.cursor]
		}
		m.form.picker = formPicker{}
		m.form.err = ""
		return m, nil
	}
	return m, nil
}

// saveForm validates and writes. A required field left empty stops here with
// the cursor moved onto it, rather than producing a config that `config
// validate` would then reject.
func (m tuiModel) saveForm() (tea.Model, tea.Cmd) {
	for i, field := range m.form.fields {
		if field.optional || strings.TrimSpace(field.displayValue()) != "" {
			continue
		}
		m.form.cursor = i
		m.form.err = field.key + " is required"
		return m, nil
	}
	if m.form.save == nil {
		m.form = formModal{}
		return m, nil
	}
	message, err := m.form.save(m.form.fields)
	if err != nil {
		m.form.err = err.Error()
		return m, nil
	}
	m.form = formModal{}
	// Reload: the editor just rewrote the file every other part of the model
	// reads, so keeping the in-memory copy would show the operator a list that
	// disagrees with what they saved.
	return m.reloadConfig(message)
}

// reloadConfig re-reads the config and rebuilds the rows, keeping the cursor
// on the same daemon by name where it still exists.
func (m tuiModel) reloadConfig(message string) (tea.Model, tea.Cmd) {
	selected := ""
	if m.cursor < len(m.rows) {
		selected = m.rows[m.cursor].name
	}
	cfg, err := loadConfig(m.cfgPath)
	if err != nil {
		m.message = "saved, but reloading the config failed: " + err.Error()
		m.messageIsErr = true
		return m, nil
	}
	reloaded := newTUIModel(cfg, m.cfgPath)
	reloaded.width, reloaded.height = m.width, m.height
	reloaded.message, reloaded.messageIsErr = message, false
	for i, row := range reloaded.rows {
		if row.name == selected {
			reloaded.cursor = i
			break
		}
	}
	reloaded.ensureCursorVisible()
	return reloaded, reloaded.refreshAllCmd()
}

// ensureVisible keeps the cursor inside the scrolled window.
func (f *formModal) ensureVisible(visible int) {
	if f.cursor < f.scroll {
		f.scroll = f.cursor
	}
	if f.cursor >= f.scroll+visible {
		f.scroll = f.cursor - visible + 1
	}
	f.scroll = max(min(f.scroll, max(len(f.fields)-visible, 0)), 0)
}

// fieldByKey finds a finished field by its config key. The save functions read
// their values through this rather than by index, so adding a field does not
// silently renumber what another one reads.
func fieldByKey(fields []formField, key string) formField {
	for _, field := range fields {
		if field.key == key {
			return field
		}
	}
	return formField{}
}

// daemonVerbCandidates lists the daemons that exist and can perform verb,
// sorted, for a context's apps.<verb> picker.
//
// This is what "nur Daemons die konfiguriert sind, und nur über Funktionen die
// auch definiert sind" means in practice. A label can do every verb; a
// label-less entry can do only what it has a command for, plus restart/reload
// when it has the stop+start pair.
func daemonVerbCandidates(cfg Config, verb string) []string {
	var out []string
	for name, daemon := range cfg.Daemons {
		if !daemon.configured() {
			continue
		}
		if strings.TrimSpace(daemon.Label) != "" {
			out = append(out, name)
			continue
		}
		if len(daemon.command(verb)) > 0 {
			out = append(out, name)
			continue
		}
		if _, _, ok := stopStartFallback(daemon, verb); ok {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}
