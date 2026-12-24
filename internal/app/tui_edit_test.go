package app

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// editTestConfig writes a config the editors can be driven against, and
// returns its path. A real file, because the save path reloads it, writes it
// and the test then reads it back - stubbing that out would test the form and
// not the thing the form is for.
func editTestConfig(t *testing.T, cfg Config) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if cfg.LocalProxy.Host == "" {
		cfg.LocalProxy = LocalProxyConfig{Host: "127.0.0.1", Port: 3128}
	}
	if cfg.CurrentContext == "" {
		cfg.CurrentContext = "home"
	}
	if cfg.Contexts == nil {
		cfg.Contexts = map[string]SwitchContext{"home": {ProxyMode: ProxyModeDirect}}
	}
	// saveConfig prints; the switch log writer is where that goes in tests.
	if err := saveConfig(path, cfg); err != nil {
		t.Fatalf("saveConfig() error = %v", err)
	}
	if err := saveRuntimeState(path, ConfigState{CurrentContext: cfg.CurrentContext}); err != nil {
		t.Fatalf("saveRuntimeState() error = %v", err)
	}
	return path
}

func loadTestConfig(t *testing.T, path string) Config {
	t.Helper()
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	return cfg
}

func TestSplitCommandLine(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		line string
		want []string
	}{
		{name: "empty", line: "", want: nil},
		{name: "plain", line: "open -a Docker", want: []string{"open", "-a", "Docker"}},
		{name: "collapses runs of spaces", line: "  open   -a    Docker  ", want: []string{"open", "-a", "Docker"}},
		{
			name: "backslash escapes a quote inside double quotes",
			line: `osascript -e "tell application \"X\" to quit"`,
			want: []string{"osascript", "-e", `tell application "X" to quit`},
		},
		{
			name: "single quotes take no escapes",
			line: `cmd 'a\b'`,
			want: []string{"cmd", `a\b`},
		},
		{
			name: "single quotes hold a space",
			line: `osascript -e 'tell application "Docker" to quit'`,
			want: []string{"osascript", "-e", `tell application "Docker" to quit`},
		},
		{
			name: "an explicit shell stays three arguments",
			line: `sh -c 'a && b'`,
			want: []string{"sh", "-c", "a && b"},
		},
		{name: "an empty quoted argument survives", line: `cmd ''`, want: []string{"cmd", ""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := splitCommandLine(tt.line); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("splitCommandLine(%q) = %#v, want %#v", tt.line, got, tt.want)
			}
		})
	}
}

// What is typed into the editor has to come back out of it unchanged, or an
// operator who opens a form and saves it without touching anything has
// silently rewritten their command.
func TestCommandLineRoundTrip(t *testing.T) {
	t.Parallel()

	argvs := [][]string{
		{"open", "-a", "Docker"},
		{"osascript", "-e", `tell application "Docker" to quit`},
		{"sh", "-c", "osascript -e 'quit' && open -a Docker"},
		{"sudo", "-n", "/bin/launchctl", "kickstart", "-k", "system/sh.brew.unbound"},
		// The case that used to be unrepresentable: both quote characters in
		// one argument, which joinCommandLine wrapped in the very character it
		// contained.
		{"sh", "-c", `echo "it's here"`},
		{"cmd", `a\b`},
	}
	for _, argv := range argvs {
		t.Run(strings.Join(argv, "_"), func(t *testing.T) {
			t.Parallel()
			got := splitCommandLine(joinCommandLine(argv))
			if !reflect.DeepEqual(got, argv) {
				t.Errorf("round trip of %#v produced %#v (via %q)", argv, got, joinCommandLine(argv))
			}
		})
	}
}

// The core promise of the daemon editor: a filled field is written, an empty
// optional one leaves no key behind.
func TestSaveDaemonFormWritesOnlyWhatIsFilled(t *testing.T) {
	path := editTestConfig(t, Config{Daemons: map[string]DaemonConfig{
		"ollama": {Label: "com.example.ollama"},
	}})
	m := tuiModel{cfg: loadTestConfig(t, path), cfgPath: path}

	fields := []formField{
		{key: fieldKeyName, value: "ollama"},
		{key: fieldKeyLabel, value: "com.example.ollama"},
		{key: fieldKeyScope, value: ""},
		{key: fieldKeyControl, value: controlProcess},
		{key: fieldKeyInterface, value: ""},
		{key: fieldKeyStatusCommand, value: "ollama ps || echo stopped"},
		{key: actionStart, value: ""},
		{key: actionStop, value: ""},
		{key: actionRestart, value: ""},
		{key: actionReload, value: ""},
	}
	if _, err := m.saveDaemonForm("ollama")(fields); err != nil {
		t.Fatalf("saveDaemonForm() error = %v", err)
	}

	got := loadTestConfig(t, path).Daemons["ollama"]
	if got.Control != controlProcess {
		t.Errorf("control = %q, want %q", got.Control, controlProcess)
	}
	if got.StatusCommand != "ollama ps || echo stopped" {
		t.Errorf("status_command = %q", got.StatusCommand)
	}
	if got.Scope != "" || got.Interface != "" {
		t.Errorf("empty fields were written: scope=%q interface=%q", got.Scope, got.Interface)
	}
	if len(got.Start) != 0 || len(got.Stop) != 0 {
		t.Errorf("empty commands were written: start=%v stop=%v", got.Start, got.Stop)
	}

	// And the file itself must not carry the keys at all, which is what
	// omitempty is for - a reader of the YAML should not see scope: "".
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{"scope:", "interface:", "start:", "reload:"} {
		if strings.Contains(string(raw), absent) {
			t.Errorf("config.yaml contains %q for a field that was left empty:\n%s", absent, raw)
		}
	}
}

// A rename moves the entry instead of duplicating it.
func TestSaveDaemonFormRenameRemovesTheOldKey(t *testing.T) {
	path := editTestConfig(t, Config{Daemons: map[string]DaemonConfig{
		"old": {Label: "com.example.thing"},
	}})
	m := tuiModel{cfg: loadTestConfig(t, path), cfgPath: path}

	fields := []formField{
		{key: fieldKeyName, value: "new"},
		{key: fieldKeyLabel, value: "com.example.thing"},
	}
	if _, err := m.saveDaemonForm("old")(fields); err != nil {
		t.Fatalf("saveDaemonForm() error = %v", err)
	}

	daemons := loadTestConfig(t, path).Daemons
	if _, stillThere := daemons["old"]; stillThere {
		t.Error("the old key survived the rename")
	}
	if daemons["new"].Label != "com.example.thing" {
		t.Errorf("new entry = %#v", daemons["new"])
	}
}

// An entry with neither a label nor a command would be hidden by
// configuredRows the moment it was saved, so the editor refuses it rather than
// letting it vanish.
func TestSaveDaemonFormRejectsAnEntryThatCanDoNothing(t *testing.T) {
	path := editTestConfig(t, Config{Daemons: map[string]DaemonConfig{"x": {Label: "com.example.x"}}})
	m := tuiModel{cfg: loadTestConfig(t, path), cfgPath: path}

	_, err := m.saveDaemonForm("x")([]formField{{key: fieldKeyName, value: "x"}})
	if err == nil {
		t.Fatal("saveDaemonForm() = nil error for an entry with nothing in it")
	}
	if !strings.Contains(err.Error(), "label") {
		t.Errorf("error %q should say a label would fix it", err)
	}
}

func TestSaveDaemonFormRejectsABadLabel(t *testing.T) {
	path := editTestConfig(t, Config{Daemons: map[string]DaemonConfig{"x": {Label: "com.example.x"}}})
	m := tuiModel{cfg: loadTestConfig(t, path), cfgPath: path}

	_, err := m.saveDaemonForm("x")([]formField{
		{key: fieldKeyName, value: "x"},
		{key: fieldKeyLabel, value: "../../../etc/evil"},
	})
	if err == nil {
		t.Fatal("saveDaemonForm() accepted a label that is not a single path element")
	}
}

// The context editor's apps: lists come from the pickers, and only the
// selected candidates are written.
func TestSaveContextFormWritesTheSelectedDaemons(t *testing.T) {
	path := editTestConfig(t, Config{
		CurrentContext: "office",
		Daemons: map[string]DaemonConfig{
			"vpn":    {Label: "com.example.vpn", Interface: "utun99"},
			"docker": {Start: []string{"open", "-a", "Docker"}, Stop: []string{"osascript", "-e", "quit"}},
		},
		Contexts: map[string]SwitchContext{"office": {ProxyMode: ProxyModeDirect}},
	})
	m := tuiModel{cfg: loadTestConfig(t, path), cfgPath: path}

	fields := []formField{
		{key: fieldKeyContextName, value: "office"},
		{key: fieldKeyProxyMode, value: ProxyModeDirect},
		{key: fieldKeyLocation, value: "Automatic"},
		{key: fieldKeyUpstreams, value: "10.0.0.1, 10.0.0.2", list: true},
		{key: "dns.resolvers", value: "", list: true},
		{key: "dns.check_host", value: "intranet.example.com"},
		{key: "dns.search_domains", value: "", list: true},
		{key: "dns.reset_to_dhcp", value: "true"},
		{key: fieldKeyPreflight, value: "", list: true},
		{key: "forwarder_proxy.proxy_server", value: ""},
		{key: "forwarder_proxy.port", value: ""},
		{key: "forwarder_proxy.username", value: ""},
		{key: "forwarder_proxy.password_keychain_service", value: ""},
		{key: "forwarder_proxy.pac_file", value: ""},
		{key: "forwarder_proxy.auth_allowlist", value: "", list: true},
		{
			key: "apps." + actionStop, kind: fieldPick,
			choices: []string{"docker", "vpn"},
			picked:  map[string]bool{"vpn": true},
		},
		{key: "apps." + actionRestart, kind: fieldPick, choices: []string{"docker", "vpn"}},
		{key: "apps." + actionReload, kind: fieldPick, choices: []string{"vpn"}},
		{
			key: "apps." + actionStart, kind: fieldPick,
			choices: []string{"docker", "vpn"},
			picked:  map[string]bool{"docker": true},
		},
	}
	if _, err := m.saveContextForm("office")(fields); err != nil {
		t.Fatalf("saveContextForm() error = %v", err)
	}

	ctx := loadTestConfig(t, path).Contexts["office"]
	if !reflect.DeepEqual(ctx.Apps.Stop, []string{"vpn"}) {
		t.Errorf("apps.stop = %v, want [vpn]", ctx.Apps.Stop)
	}
	if !reflect.DeepEqual(ctx.Apps.Start, []string{"docker"}) {
		t.Errorf("apps.start = %v, want [docker]", ctx.Apps.Start)
	}
	if len(ctx.Apps.Restart) != 0 || len(ctx.Apps.Reload) != 0 {
		t.Errorf("unpicked lists were written: restart=%v reload=%v", ctx.Apps.Restart, ctx.Apps.Reload)
	}
	if !reflect.DeepEqual(ctx.Upstreams, []string{"10.0.0.1", "10.0.0.2"}) {
		t.Errorf("upstreams = %v", ctx.Upstreams)
	}
	if !ctx.DNS.ResetToDHCP {
		t.Error("dns.reset_to_dhcp was not written")
	}
	if ctx.ForwarderProxy != nil {
		t.Errorf("an empty forwarder_proxy block was written: %#v", ctx.ForwarderProxy)
	}
}

// The editor applies the same forward-mode check as `config validate` and
// `proxy run`, because a forward context with no upstream connects directly
// while everything points at it - and saving it from the TUI must not be the
// one way to get into that state quietly.
func TestSaveContextFormRefusesForwardWithoutUpstream(t *testing.T) {
	path := editTestConfig(t, Config{
		CurrentContext: "office",
		Alpaca:         AlpacaConfig{Enabled: true, Command: []string{"alpaca", "-C", placeholderPACFile}},
		Contexts:       map[string]SwitchContext{"office": {ProxyMode: ProxyModeDirect}},
	})
	m := tuiModel{cfg: loadTestConfig(t, path), cfgPath: path}

	fields := []formField{
		{key: fieldKeyContextName, value: "office"},
		{key: fieldKeyProxyMode, value: ProxyModeForward},
		{key: "forwarder_proxy.proxy_server", value: "proxy.example.com"},
		{key: "forwarder_proxy.port", value: "8080"},
		{key: "forwarder_proxy.username", value: "user"},
		{key: "forwarder_proxy.password_keychain_service", value: "svc"},
		{key: "forwarder_proxy.pac_file", value: ""},
	}
	_, err := m.saveContextForm("office")(fields)
	if err == nil {
		t.Fatal("saveContextForm() accepted a forward context with no PAC and no {{upstream_proxy}}")
	}
	if !strings.Contains(err.Error(), "upstream") {
		t.Errorf("error %q should name the missing upstream", err)
	}
}

func TestSaveContextFormRejectsABadPort(t *testing.T) {
	path := editTestConfig(t, Config{CurrentContext: "home"})
	m := tuiModel{cfg: loadTestConfig(t, path), cfgPath: path}

	_, err := m.saveContextForm("home")([]formField{
		{key: fieldKeyContextName, value: "home"},
		{key: fieldKeyProxyMode, value: ProxyModeDirect},
		{key: "forwarder_proxy.proxy_server", value: "proxy.example.com"},
		{key: "forwarder_proxy.port", value: "eighty"},
	})
	if err == nil {
		t.Fatal("saveContextForm() accepted a non-numeric port")
	}
}

// daemonVerbCandidates is what makes "only daemons that are configured, and
// only through functions that are defined" true rather than aspirational.
func TestDaemonVerbCandidates(t *testing.T) {
	t.Parallel()

	cfg := Config{Daemons: map[string]DaemonConfig{
		"vpn":         {Label: "com.example.vpn"},
		"docker":      {Start: []string{"open", "-a", "Docker"}, Stop: []string{"osascript", "-e", "quit"}},
		"startonly":   {Start: []string{"open", "-a", "Thing"}},
		"statusonly":  {StatusCommand: "echo hi"},
		"placeholder": {},
	}}

	tests := []struct {
		verb string
		want []string
	}{
		// A label can do everything. docker has the stop+start pair, so it
		// covers restart and reload too. startonly can only start.
		{verb: actionStart, want: []string{"docker", "startonly", "vpn"}},
		{verb: actionStop, want: []string{"docker", "vpn"}},
		{verb: actionRestart, want: []string{"docker", "vpn"}},
		{verb: actionReload, want: []string{"docker", "vpn"}},
	}
	for _, tt := range tests {
		t.Run(tt.verb, func(t *testing.T) {
			t.Parallel()
			if got := daemonVerbCandidates(cfg, tt.verb); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("daemonVerbCandidates(%q) = %v, want %v", tt.verb, got, tt.want)
			}
		})
	}
}

// The alpaca row has no daemons: entry to edit, so D has to say so rather
// than open a form whose save could not go anywhere.
func TestDaemonFormRefusedForAlpaca(t *testing.T) {
	t.Parallel()

	m := tuiModel{rows: []daemonRow{{name: appAlpaca, kind: daemonKindAlpaca}}}
	updated, _ := m.openDaemonEditor(appAlpaca)
	got := asTUI(t, updated)
	if got.form.open {
		t.Error("D opened an editor for macswitcher's own launch agent")
	}
	if !got.messageIsErr || !strings.Contains(got.message, "own launch agent") {
		t.Errorf("message = %q, want an explanation", got.message)
	}
}

// Walking the form with the keyboard: enter opens the text editor, typing
// lands in the field, and x empties it again.
func TestFormTextFieldEditing(t *testing.T) {
	t.Parallel()

	m := tuiModel{}
	m = m.openForm("test", "test", []formField{
		{key: fieldKeyLabel, kind: fieldText, optional: true},
	}, nil)

	model, _ := m.handleFormKey(tea.KeyMsg{Type: tea.KeyEnter})
	m = asTUI(t, model)
	if !m.form.editing {
		t.Fatal("enter did not open the text editor")
	}
	for _, r := range "com.example.x" {
		model, _ = m.handleFormKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		m = asTUI(t, model)
	}
	model, _ = m.handleFormKey(tea.KeyMsg{Type: tea.KeyEnter})
	m = asTUI(t, model)
	if m.form.editing {
		t.Error("enter did not close the text editor")
	}
	if got := m.form.fields[0].value; got != "com.example.x" {
		t.Fatalf("field value = %q, want %q", got, "com.example.x")
	}

	model, _ = m.handleFormKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	m = asTUI(t, model)
	if got := m.form.fields[0].value; got != "" {
		t.Errorf("x did not clear the field: %q", got)
	}
}

// The multi-select picker: space toggles, enter commits, esc discards.
func TestFormPickerToggleAndCommit(t *testing.T) {
	t.Parallel()

	m := tuiModel{}
	m = m.openForm("test", "test", []formField{{
		key: "apps.stop", kind: fieldPick, optional: true,
		choices: []string{"docker", "vpn"},
		picked:  map[string]bool{},
	}}, nil)

	press := func(m tuiModel, msg tea.KeyMsg) tuiModel {
		model, _ := m.handleFormKey(msg)
		return asTUI(t, model)
	}
	enter := tea.KeyMsg{Type: tea.KeyEnter}
	space := tea.KeyMsg{Type: tea.KeySpace}

	m = press(m, enter)
	if !m.form.picker.open {
		t.Fatal("enter did not open the picker")
	}
	m = press(m, space) // toggle docker
	m = press(m, tea.KeyMsg{Type: tea.KeyDown})
	m = press(m, space) // toggle vpn
	m = press(m, enter)
	if m.form.picker.open {
		t.Error("enter did not close the picker")
	}
	if got := m.form.fields[0].pickedList(); !reflect.DeepEqual(got, []string{"docker", "vpn"}) {
		t.Fatalf("picked = %v, want [docker vpn]", got)
	}

	// esc must discard, not commit.
	m = press(m, enter)
	m = press(m, space) // would untoggle docker
	m = press(m, tea.KeyMsg{Type: tea.KeyEsc})
	if got := m.form.fields[0].pickedList(); !reflect.DeepEqual(got, []string{"docker", "vpn"}) {
		t.Errorf("esc committed the change: picked = %v", got)
	}
}

// A required field left empty stops the save and parks the cursor on it.
func TestFormSaveBlocksOnARequiredField(t *testing.T) {
	t.Parallel()

	saved := false
	m := tuiModel{}
	m = m.openForm("test", "test", []formField{
		{key: fieldKeyLabel, kind: fieldText, optional: true},
		{key: fieldKeyName, kind: fieldText},
	}, func([]formField) (string, error) { saved = true; return "", nil })

	model, _ := m.handleFormKey(tea.KeyMsg{Type: tea.KeyCtrlS})
	got := asTUI(t, model)
	if saved {
		t.Error("the form saved with a required field empty")
	}
	if got.form.cursor != 1 {
		t.Errorf("cursor = %d, want it moved onto the offending field (1)", got.form.cursor)
	}
	if !strings.Contains(got.form.err, fieldKeyName) {
		t.Errorf("err = %q, want it to name the field", got.form.err)
	}
}

// Every key the ? overlay documents for the list has to actually be bound, or
// the help is fiction. The reverse direction is not checked: aliases like k/j
// are deliberately not all listed.
func TestHelpDocumentsOnlyRealListKeys(t *testing.T) {
	t.Parallel()

	bound := map[string]bool{
		"enter": true, "l": true, "r": true, "q": true, "esc": true,
		"S": true, "D": true, "C": true, "?": true, "y": true,
		"up": true, "down": true, "k": true, "j": true,
		"space": true, "tab": true, "f": true, "x": true, "ctrl+s": true,
		"pgup": true, "pgdn": true,
	}
	for verb := range actionKeys {
		bound[verb] = true
	}
	for _, section := range helpSections() {
		for _, row := range section.rows {
			// Split the "↑/↓ or k/j" style cells back into individual keys.
			for _, part := range strings.FieldsFunc(row.keys, func(r rune) bool {
				return r == ' ' || r == ',' || r == '/'
			}) {
				part = strings.TrimSpace(part)
				switch part {
				case "", "or", "↑", "↓":
					continue
				}
				if !bound[part] {
					t.Errorf("? documents key %q in section %q, which nothing binds", part, section.title)
				}
			}
		}
	}
}

// A context edit must touch exactly one context file. On a real machine the
// context files are symlinks into other repositories, heavily commented and
// version-controlled there, so rewriting all of them to change one would strip
// every comment in two repos.
func TestSaveContextFormTouchesOnlyItsOwnFile(t *testing.T) {
	path := editTestConfig(t, Config{
		CurrentContext: "office",
		Contexts: map[string]SwitchContext{
			"office": {ProxyMode: ProxyModeDirect},
			"home":   {ProxyMode: ProxyModeDirect},
		},
	})
	// A comment is the canary: yaml.Marshal cannot preserve one, so if the
	// other context's file is rewritten at all, this vanishes.
	otherFile := filepath.Join(filepath.Dir(path), "contexts", "home.yaml")
	canary := "# hand-written, must survive an edit to a DIFFERENT context\n"
	original, err := os.ReadFile(otherFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherFile, append([]byte(canary), original...), 0o600); err != nil {
		t.Fatal(err)
	}
	globalBefore, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	m := tuiModel{cfg: loadTestConfig(t, path), cfgPath: path}
	if _, err := m.saveContextForm("office")([]formField{
		{key: fieldKeyContextName, value: "office"},
		{key: fieldKeyProxyMode, value: ProxyModeOff},
	}); err != nil {
		t.Fatalf("saveContextForm() error = %v", err)
	}

	after, err := os.ReadFile(otherFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), strings.TrimSpace(canary)) {
		t.Errorf("editing office rewrote home.yaml and lost its comment:\n%s", after)
	}
	globalAfter, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(globalBefore) != string(globalAfter) {
		t.Error("a context edit rewrote config.yaml, which holds no contexts at all")
	}
	// And the edit itself landed.
	if got := loadTestConfig(t, path).Contexts["office"].ProxyMode; got != ProxyModeOff {
		t.Errorf("office proxy_mode = %q, want %q", got, ProxyModeOff)
	}
}

// The mirror: a daemon edit must not rewrite any context file.
func TestSaveDaemonFormTouchesOnlyTheGlobalFile(t *testing.T) {
	path := editTestConfig(t, Config{
		Daemons:  map[string]DaemonConfig{"vpn": {Label: "com.example.vpn"}},
		Contexts: map[string]SwitchContext{"home": {ProxyMode: ProxyModeDirect}},
	})
	contextFile := filepath.Join(filepath.Dir(path), "contexts", "home.yaml")
	before, err := os.ReadFile(contextFile)
	if err != nil {
		t.Fatal(err)
	}

	m := tuiModel{cfg: loadTestConfig(t, path), cfgPath: path}
	if _, err := m.saveDaemonForm("vpn")([]formField{
		{key: fieldKeyName, value: "vpn"},
		{key: fieldKeyLabel, value: "com.example.vpn"},
		{key: fieldKeyInterface, value: "utun99"},
	}); err != nil {
		t.Fatalf("saveDaemonForm() error = %v", err)
	}

	after, err := os.ReadFile(contextFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Error("a daemon edit rewrote a context file")
	}
	if got := loadTestConfig(t, path).Daemons["vpn"].Interface; got != "utun99" {
		t.Errorf("interface = %q, want utun99", got)
	}
}

// Renaming a context has to take its file and current_context with it, or the
// next command fails with "current_context does not exist" and the old file is
// picked up again as a duplicate.
func TestSaveContextFormRenameMovesFileAndState(t *testing.T) {
	path := editTestConfig(t, Config{
		CurrentContext: "old",
		Contexts:       map[string]SwitchContext{"old": {ProxyMode: ProxyModeDirect}},
	})
	m := tuiModel{cfg: loadTestConfig(t, path), cfgPath: path}

	if _, err := m.saveContextForm("old")([]formField{
		{key: fieldKeyContextName, value: "new"},
		{key: fieldKeyProxyMode, value: ProxyModeDirect},
	}); err != nil {
		t.Fatalf("saveContextForm() error = %v", err)
	}

	oldFile := filepath.Join(filepath.Dir(path), "contexts", "old.yaml")
	if _, err := os.Stat(oldFile); err == nil {
		t.Error("the old context file survived the rename")
	}
	cfg := loadTestConfig(t, path)
	if _, stillThere := cfg.Contexts["old"]; stillThere {
		t.Error("the old context key survived the rename")
	}
	if cfg.CurrentContext != "new" {
		t.Errorf("current_context = %q, want it to follow the rename to new", cfg.CurrentContext)
	}
}

func TestSaveContextFormRejectsABadName(t *testing.T) {
	path := editTestConfig(t, Config{CurrentContext: "home"})
	m := tuiModel{cfg: loadTestConfig(t, path), cfgPath: path}

	for _, name := range []string{"", "   ", "../evil", "two words", "sub/dir"} {
		if _, err := m.saveContextForm("home")([]formField{
			{key: fieldKeyContextName, value: name},
			{key: fieldKeyProxyMode, value: ProxyModeDirect},
		}); err == nil {
			t.Errorf("saveContextForm() accepted the name %q", name)
		}
	}
}

// The context editor writes the network block from one field per service, and
// an empty field must leave that service out entirely - "not mentioned" is
// what makes a context stop at the services it actually knows about.
func TestSaveContextFormWritesTheNetworkBlock(t *testing.T) {
	path := editTestConfig(t, Config{
		CurrentContext: "lab",
		Contexts:       map[string]SwitchContext{"lab": {ProxyMode: ProxyModeDirect}},
	})
	m := tuiModel{cfg: loadTestConfig(t, path), cfgPath: path}

	if _, err := m.saveContextForm("lab")([]formField{
		{key: fieldKeyContextName, value: "lab"},
		{key: fieldKeyProxyMode, value: ProxyModeDirect},
		{key: "network.Wi-Fi", value: "10.0.0.50/24 via 10.0.0.1"},
		{key: "network.Thunderbolt Bridge", value: "dhcp"},
		{key: "network.iPhone USB", value: ""},
	}); err != nil {
		t.Fatalf("saveContextForm() error = %v", err)
	}

	got := loadTestConfig(t, path).Contexts["lab"].Network
	// Viper lower-cases map keys on the way back in, which is exactly why
	// applying them resolves case-insensitively.
	wifi, ok := got["wi-fi"]
	if !ok {
		t.Fatalf("network has no Wi-Fi entry: %#v", got)
	}
	if wifi.IPv4 != ipv4ModeManual || wifi.Address != "10.0.0.50" || wifi.Router != "10.0.0.1" {
		t.Errorf("Wi-Fi = %#v", wifi)
	}
	if bridge := got["thunderbolt bridge"]; bridge.IPv4 != ipv4ModeDHCP {
		t.Errorf("Thunderbolt Bridge = %#v, want ipv4: dhcp", bridge)
	}
	if _, present := got["iphone usb"]; present {
		t.Error("an empty field produced a network entry; empty must mean 'leave it alone'")
	}
}

// All fields empty means no block at all, not an empty one.
func TestSaveContextFormOmitsAnEmptyNetworkBlock(t *testing.T) {
	path := editTestConfig(t, Config{
		CurrentContext: "lab",
		Contexts: map[string]SwitchContext{"lab": {
			ProxyMode: ProxyModeDirect,
			Network:   map[string]NetworkServiceConfig{"wi-fi": {IPv4: ipv4ModeDHCP}},
		}},
	})
	m := tuiModel{cfg: loadTestConfig(t, path), cfgPath: path}

	if _, err := m.saveContextForm("lab")([]formField{
		{key: fieldKeyContextName, value: "lab"},
		{key: fieldKeyProxyMode, value: ProxyModeDirect},
		{key: "network.Wi-Fi", value: ""},
	}); err != nil {
		t.Fatalf("saveContextForm() error = %v", err)
	}
	if got := loadTestConfig(t, path).Contexts["lab"].Network; len(got) != 0 {
		t.Errorf("network = %#v, want it gone entirely", got)
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(path), "contexts", "lab.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "network:") {
		t.Errorf("the file still declares an empty network block:\n%s", raw)
	}
}

// A static configuration that cannot reach its own gateway is refused by the
// editor, not discovered at the next switch when the machine goes quiet.
func TestSaveContextFormRejectsAnUnreachableGateway(t *testing.T) {
	path := editTestConfig(t, Config{
		CurrentContext: "lab",
		Contexts:       map[string]SwitchContext{"lab": {ProxyMode: ProxyModeDirect}},
	})
	m := tuiModel{cfg: loadTestConfig(t, path), cfgPath: path}

	_, err := m.saveContextForm("lab")([]formField{
		{key: fieldKeyContextName, value: "lab"},
		{key: fieldKeyProxyMode, value: ProxyModeDirect},
		{key: "network.Wi-Fi", value: "10.0.0.50/24 via 192.168.1.1"},
	})
	if err == nil {
		t.Fatal("saveContextForm() accepted an address and router in different subnets")
	}
	if !strings.Contains(err.Error(), "subnet") {
		t.Errorf("error %q should explain that the gateway is unreachable", err)
	}
}

// The editor offers a field for every service the machine has AND every one
// the context already names, so a dock that is unplugged today does not lose
// its configuration to a save.
func TestEditableNetworkServicesIncludesAbsentButConfigured(t *testing.T) {
	t.Parallel()

	ctx := SwitchContext{Network: map[string]NetworkServiceConfig{
		"some dock that is not plugged in": {IPv4: ipv4ModeDHCP},
	}}
	got := editableNetworkServices(ctx)
	if !slices.Contains(got, "some dock that is not plugged in") {
		t.Errorf("editableNetworkServices() = %v, want it to include the configured-but-absent service", got)
	}
}
