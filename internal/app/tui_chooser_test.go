package app

import (
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func chooserTestConfig() Config {
	return Config{
		CurrentContext: "office",
		Daemons: map[string]DaemonConfig{
			"vpn":         {Label: "com.example.vpn", Interface: "utun99"},
			"unbound":     {Label: "sh.brew.unbound", Scope: daemonScopeSystem},
			"ollama":      {Label: "com.example.ollama", Control: controlProcess},
			"docker":      {Start: []string{"open", "-a", "Docker"}, Stop: []string{"osascript", "-e", "quit"}},
			"placeholder": {},
		},
		Contexts: map[string]SwitchContext{
			"office": {ProxyMode: ProxyModeForward, ForwarderProxy: &ForwarderProxyConfig{ProxyServer: "proxy.example.com"}},
			"home":   {ProxyMode: ProxyModeDirect},
		},
	}
}

// The chooser must offer EVERY daemons: entry, including the ones the main
// list hides for having nothing in them - those are exactly the ones you open
// the editor to fill in, so hiding them here too would make them unreachable.
func TestDaemonChooserOffersEveryEntryPlusNew(t *testing.T) {
	t.Parallel()

	m := tuiModel{cfg: chooserTestConfig()}
	updated, _ := m.openDaemonChooser()
	got := asTUI(t, updated)

	names := make([]string, 0, len(got.chooser.entries))
	for _, entry := range got.chooser.entries {
		names = append(names, entry.name)
	}
	for _, want := range []string{"docker", "ollama", "placeholder", "unbound", "vpn", chooserNewEntry} {
		if !slices.Contains(names, want) {
			t.Errorf("the daemon chooser has no entry for %q: %v", want, names)
		}
	}
	// The placeholder is hidden from the main list; the chooser is where it
	// has to remain reachable.
	if len(newTUIModel(chooserTestConfig(), "").rows) == len(got.chooser.entries) {
		t.Error("the chooser is showing the same set as the hidden-filtered list")
	}
}

// Every context, not just the active one, and the active one is marked.
func TestContextChooserOffersEveryContext(t *testing.T) {
	t.Parallel()

	m := tuiModel{cfg: chooserTestConfig()}
	updated, _ := m.openContextChooser()
	got := asTUI(t, updated)

	var current []string
	names := make([]string, 0, len(got.chooser.entries))
	for _, entry := range got.chooser.entries {
		names = append(names, entry.name)
		if entry.current {
			current = append(current, entry.name)
		}
	}
	for _, want := range []string{"home", "office", chooserNewEntry} {
		if !slices.Contains(names, want) {
			t.Errorf("the context chooser has no entry for %q: %v", want, names)
		}
	}
	if len(current) != 1 || current[0] != "office" {
		t.Errorf("entries marked current = %v, want exactly [office]", current)
	}
	// It opens on the active context rather than at the top, since that is the
	// one most edits are aimed at.
	if got.chooser.entries[got.chooser.cursor].name != "office" {
		t.Errorf("cursor opened on %q, want office", got.chooser.entries[got.chooser.cursor].name)
	}
}

// Enter on "+ new" opens an editor with an empty name, which is what makes
// adding an entry possible at all.
func TestChooserNewOpensAnEmptyEditor(t *testing.T) {
	t.Parallel()

	m := tuiModel{cfg: chooserTestConfig()}
	updated, _ := m.openDaemonChooser()
	got := asTUI(t, updated)
	got.chooser.cursor = chooserIndexOf(got.chooser.entries, chooserNewEntry)

	updated, _ = got.handleChooserKey(tea.KeyMsg{Type: tea.KeyEnter})
	got = asTUI(t, updated)
	if !got.form.open {
		t.Fatal("enter on \"+ new\" did not open an editor")
	}
	if got.chooser.open {
		t.Error("the chooser stayed open behind the editor")
	}
	if got.form.subject != "" {
		t.Errorf("the new-entry editor opened on subject %q, want empty", got.form.subject)
	}
	if name := fieldByKey(got.form.fields, fieldKeyName).value; name != "" {
		t.Errorf("the name field is prefilled with %q", name)
	}
}

// Editing an existing entry prefills from the config rather than from the row.
func TestChooserOpensTheChosenEntry(t *testing.T) {
	t.Parallel()

	m := tuiModel{cfg: chooserTestConfig()}
	updated, _ := m.openDaemonChooser()
	got := asTUI(t, updated)
	got.chooser.cursor = chooserIndexOf(got.chooser.entries, "ollama")

	updated, _ = got.handleChooserKey(tea.KeyMsg{Type: tea.KeyEnter})
	got = asTUI(t, updated)
	if fieldByKey(got.form.fields, fieldKeyName).value != "ollama" {
		t.Errorf("name = %q, want ollama", fieldByKey(got.form.fields, fieldKeyName).value)
	}
	if fieldByKey(got.form.fields, fieldKeyControl).value != controlProcess {
		t.Errorf("control was not prefilled: %#v", fieldByKey(got.form.fields, fieldKeyControl))
	}
}

// esc backs out without opening anything.
func TestChooserEscapeClosesWithoutEditing(t *testing.T) {
	t.Parallel()

	m := tuiModel{cfg: chooserTestConfig()}
	updated, _ := m.openContextChooser()
	got := asTUI(t, updated)

	updated, _ = got.handleChooserKey(tea.KeyMsg{Type: tea.KeyEsc})
	got = asTUI(t, updated)
	if got.chooser.open || got.form.open {
		t.Error("esc left a modal open")
	}
}

// The summaries are what make the list pickable without opening every entry.
func TestChooserSummaries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  DaemonConfig
		want string
	}{
		{name: "label", cfg: DaemonConfig{Label: "com.example.x"}, want: "com.example.x"},
		{name: "system scope is flagged", cfg: DaemonConfig{Label: "a", Scope: daemonScopeSystem}, want: "[system]"},
		{name: "process control is flagged", cfg: DaemonConfig{Label: "a", Control: controlProcess}, want: "[process]"},
		{name: "label-less lists its verbs", cfg: DaemonConfig{Start: []string{"x"}}, want: "no launchd job (start)"},
		{name: "status only", cfg: DaemonConfig{StatusCommand: "echo"}, want: "status only"},
		{name: "empty says so", cfg: DaemonConfig{}, want: "empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := daemonSummary(tt.cfg); !strings.Contains(got, tt.want) {
				t.Errorf("daemonSummary() = %q, want it to mention %q", got, tt.want)
			}
		})
	}
}
