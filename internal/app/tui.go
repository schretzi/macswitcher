package app

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"gopkg.in/yaml.v3"
)

// daemonKind selects which extra, daemon-specific detail lines tuiModel
// gathers for a row, beyond the generic launchd state.
type daemonKind int

const (
	daemonKindAlpaca daemonKind = iota
	daemonKindUnbound
	daemonKindKerberos
	// daemonKindGeneric is any operator-configured daemon: plain launchd
	// state plus, if configured, StatusCommand's output.
	daemonKindGeneric
)

// daemonRow is one line of the TUI: a launchd agent plus the
// daemon-specific detail lines gathered for it.
type daemonRow struct {
	name      string // display name shown in the TUI
	configKey string // dotted key under daemons: in config.yaml, e.g. "kerberos_keep_alive"
	label     string
	scope     string
	kind      daemonKind
	// cfgDaemon is the full config entry: it decides how an action is
	// performed (its own command, or launchctl from label+scope+control) and
	// supplies StatusCommand for the generic detail path.
	cfgDaemon DaemonConfig
	status    daemonStatus
	extra     []string
}

type tuiModel struct {
	cfg Config
	// cfgPath is kept so the switch modal can pass --config to the child
	// process and reload the config after a switch rewrote current_context.
	cfgPath string
	rows    []daemonRow
	cursor  int
	// listOffset is the index of the first row currently shown, used to
	// scroll the list when it has more rows than fit the terminal - the
	// list used to print every row plus its detail lines, unconditionally,
	// and overflowed the screen long before this ever mattered.
	listOffset int
	width      int
	height     int
	// headerLines summarizes the active context, its DNS forwarders, and its
	// proxy status - refreshed alongside the rows rather than recomputed on
	// every render, since it reads the unbound forwarders file.
	headerLines  []string
	message      string
	messageIsErr bool
	quitting     bool
	logs         logModal
	switcher     switchModal
	// detail shows one row's gathered extra information on demand (enter),
	// which used to be printed unconditionally under every row in the list.
	detail detailModal
	// chooser is the "which one?" list that D and C open first. See
	// tui_chooser.go.
	chooser chooserModal
	// form is the config editor the chooser hands off to. See tui_form.go.
	form formModal
	// help is the ? overlay listing every binding.
	help helpModal
	// pending is a destructive action on a connectivity-critical daemon that
	// is waiting for a y/n answer. nil when nothing is being confirmed.
	pending *pendingAction
}

// Observe starts the interactive TUI showing macswitcher's own Alpaca agent,
// unbound, and any external launchd jobs configured under `daemons:`.
func RunTUI(cfgPath string) error {
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		return err
	}
	m := newTUIModel(cfg, cfgPath)
	p := tea.NewProgram(m, tea.WithAltScreen())
	_, err = p.Run()
	return err
}

// coreDaemonRows are the rows macswitcher has built-in knowledge of, in the
// order they are shown. They come first because they are what the tool is
// about: the proxy it runs itself, the resolver it rewrites, and the ticket
// its proxy authenticates with.
//
// unbound and kerberos_keep_alive are keyed by name here and nowhere else
// matters: macswitcher rewrites unbound's forwarders file on every switch and
// reads KerberosKeepAlive's own config to find the ccache that becomes
// alpaca's KRB5CCNAME. Those integrations are what the names buy; the rows
// themselves are not special, and an unconfigured one is dropped below like
// any other.
func coreDaemonRows(cfg Config) []daemonRow {
	return []daemonRow{
		// macswitcher's own job, so its label comes from internal/service
		// rather than from config: it is not something the user can point
		// elsewhere, and it is therefore always configured.
		{name: appAlpaca, configKey: "", label: launchAgentService().Label(), scope: daemonScopeUser, kind: daemonKindAlpaca},
		{
			name: appUnbound, configKey: appUnbound,
			label: cfg.Daemons[appUnbound].Label, scope: cfg.Daemons[appUnbound].Scope,
			kind: daemonKindUnbound, cfgDaemon: cfg.Daemons[appUnbound],
		},
		{
			name: "kerberoskeepalive", configKey: "kerberos_keep_alive",
			label: cfg.Daemons["kerberos_keep_alive"].Label, scope: cfg.Daemons["kerberos_keep_alive"].Scope,
			kind: daemonKindKerberos, cfgDaemon: cfg.Daemons["kerberos_keep_alive"],
		},
	}
}

func newTUIModel(cfg Config, cfgPath string) tuiModel {
	rows := append(coreDaemonRows(cfg), genericDaemonRows(cfg)...)
	rows = configuredRows(rows)
	return tuiModel{cfg: cfg, cfgPath: cfgPath, rows: rows, headerLines: tuiHeaderLines(cfg)}
}

// configuredRows drops every row that describes nothing.
//
// The core rows above are built whether or not the config mentions them, so a
// machine with no `daemons.unbound` used to get a permanent
// "unbound  not configured (set daemons.unbound.label)" line - a row that
// could not be started, stopped, inspected or opened, advertising a daemon
// this setup does not use. The same went for any entry someone had sketched
// out and left empty.
//
// A row survives if it has a label, a status_command, or any action command -
// i.e. if there is something macswitcher could show or do. The alpaca row
// always qualifies; its label is macswitcher's own.
//
// Hidden, not greyed out: an operator who wants a daemon in the list adds it
// to `daemons:`, and until then its absence is the correct report.
func configuredRows(rows []daemonRow) []daemonRow {
	out := make([]daemonRow, 0, len(rows))
	for _, row := range rows {
		if row.name == appAlpaca || row.cfgDaemon.configured() {
			out = append(out, row)
		}
	}
	return out
}

// tuiHeaderLineCount is the number of lines tuiHeaderLines always
// returns, context-not-found fallback included. listView's layout math and
// visibleRowCount both need this fixed ahead of ever calling it, so it is a
// constant rather than len(tuiHeaderLines(...)).
const tuiHeaderLineCount = 3

// tuiHeaderLines summarizes what a switch actually changed last: the
// active context, the DNS forwarders it is currently using, and the proxy
// path requests take - the three things "what network am I on and is it
// working" needs without opening a single row's detail.
func tuiHeaderLines(cfg Config) []string {
	ctx, ok := cfg.Contexts[cfg.CurrentContext]
	if !ok {
		return []string{
			fmt.Sprintf("context: %s (not found in config)", cfg.CurrentContext),
			"dns: unknown",
			"proxy: unknown",
		}
	}
	loc := strings.TrimSpace(ctx.MacOSNetworkLocation)
	if loc == "" {
		loc = "(unchanged)"
	}
	line1 := fmt.Sprintf("context: %s   location: %s", cfg.CurrentContext, loc)

	forwarders := currentUnboundForwarders(cfg.Unbound.ForwardersFile)
	dnsSummary := "no forwarders configured"
	if len(forwarders) > 0 {
		dnsSummary = strings.Join(forwarders, ", ")
	}
	line2 := fmt.Sprintf("dns: resolver %s -> %s", cfg.DNS.LocalResolver, dnsSummary)

	proxySummary := ctx.ProxyMode
	if isForwardProxyMode(ctx.ProxyMode) && ctx.ForwarderProxy != nil {
		fp := ctx.ForwarderProxy
		proxySummary = fmt.Sprintf("forward -> %s:%d", fp.ProxyServer, fp.Port)
	}
	line3 := fmt.Sprintf("proxy: %s   filter_proxy: %s", proxySummary, filterProxyStatusLine(cfg, ctx))

	return []string{line1, line2, line3}
}

// headerRefreshMsg replaces headerLines, delivered on the same cadence as the
// row refreshes (Init, tick, and explicit "r") so the header never reads the
// forwarders file on every keypress or render.
type headerRefreshMsg struct{ lines []string }

func refreshHeaderCmd(cfg Config) tea.Cmd {
	return func() tea.Msg { return headerRefreshMsg{lines: tuiHeaderLines(cfg)} }
}

// genericDaemonRows turns every daemons: entry except the core ones into a
// configuration-owned row, in alphabetical order.
//
// A row needs no label: a label-less entry is a plain program (Docker Desktop
// is started with `open -a`), so it gets no launchd state but is still listed,
// still runs its status_command, and is still actionable through its own
// commands. See DaemonConfig.
func genericDaemonRows(cfg Config) []daemonRow {
	extraKeys := make([]string, 0, len(cfg.Daemons))
	for key := range cfg.Daemons {
		if key != appUnbound && key != "kerberos_keep_alive" {
			extraKeys = append(extraKeys, key)
		}
	}
	sort.Strings(extraKeys)
	rows := make([]daemonRow, 0, len(extraKeys))
	for _, key := range extraKeys {
		daemonCfg := cfg.Daemons[key]
		rows = append(rows, daemonRow{
			name: key, configKey: key,
			label: daemonCfg.Label, scope: daemonCfg.Scope,
			kind: daemonKindGeneric, cfgDaemon: daemonCfg,
		})
	}
	return rows
}

func (m tuiModel) Init() tea.Cmd {
	cmds := make([]tea.Cmd, 0, len(m.rows)+2)
	for i := range m.rows {
		cmds = append(cmds, refreshRowCmd(m.cfg, i, m.rows[i]))
	}
	cmds = append(cmds, refreshHeaderCmd(m.cfg), tickCmd())
	return tea.Batch(cmds...)
}

type refreshMsg struct {
	index  int
	status daemonStatus
	extra  []string
}

type actionResultMsg struct {
	index int
	verb  string
	err   error
}

type tickMsg time.Time

func tickCmd() tea.Cmd {
	return tea.Tick(5*time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func refreshRowCmd(cfg Config, index int, row daemonRow) tea.Cmd {
	return func() tea.Msg {
		status := inspectDaemon(row.label, row.scope)
		// A label-less entry has no launchd state, so its own running_command
		// is the only thing that can answer whether it is up.
		if strings.TrimSpace(row.label) == "" {
			if running, known := probeRunning(row.cfgDaemon); known {
				status.Err = nil
				status.Installed = true
				status.Running = running
				status.Probed = true
			}
		}
		return refreshMsg{index: index, status: status, extra: gatherExtra(cfg, row)}
	}
}

// gatherExtra collects a row's detail lines: core-component diagnostics or a
// configured generic status command.
func gatherExtra(cfg Config, row daemonRow) []string {
	switch row.kind {
	case daemonKindAlpaca:
		return alpacaDetail(cfg)
	case daemonKindUnbound:
		return unboundDetail(cfg)
	case daemonKindKerberos:
		return kerberosDetail()
	case daemonKindGeneric:
		return genericDetail(row.cfgDaemon)
	default:
		return nil
	}
}

func alpacaDetail(cfg Config) []string {
	if !cfg.Alpaca.Enabled {
		return []string{"alpaca is disabled globally (alpaca.enabled: false)"}
	}
	ctx, ok := cfg.Contexts[cfg.CurrentContext]
	if !ok {
		return []string{fmt.Sprintf("current context %q not found", cfg.CurrentContext)}
	}
	if ctx.Alpaca != nil && !ctx.Alpaca.Enabled {
		return []string{fmt.Sprintf("alpaca is disabled for context %q", cfg.CurrentContext)}
	}
	lines := []string{fmt.Sprintf("context %q, proxy_mode=%s", cfg.CurrentContext, ctx.ProxyMode)}
	switch {
	case isForwardProxyMode(ctx.ProxyMode) && ctx.ForwarderProxy != nil:
		fp := ctx.ForwarderProxy
		// alpaca decides per request: Negotiate if a ticket is available,
		// Basic from the Keychain password otherwise.
		lines = append(lines, fmt.Sprintf("forwarding -> %s:%d via negotiate-then-basic", fp.ProxyServer, fp.Port))
	case isForwardProxyMode(ctx.ProxyMode):
		lines = append(lines, "proxy_mode is forward but forwarder_proxy is not configured")
	default:
		lines = append(lines, "no upstream forwarding (direct or off)")
	}
	return lines
}

// unboundDetail shows what unbound is actually forwarding to.
func unboundDetail(cfg Config) []string {
	path := strings.TrimSpace(cfg.Unbound.ForwardersFile)
	if path == "" {
		return []string{"not configured (set unbound.forwarders_file to enable)"}
	}
	forwarders := currentUnboundForwarders(path)
	if len(forwarders) == 0 {
		return []string{"no forward-addr entries in " + path}
	}
	return []string{"forwarders: " + strings.Join(forwarders, ", ")}
}

// kerberosCcacheFromKeepAlive reads KerberosKeepAlive's own config and returns
// the ccache path of its first profile. The service owns that file, so this is
// the one place the proxy integration discovers the ticket it refreshes.
func kerberosCcacheFromKeepAlive() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(home, ".config", "kerberoskeepalive", "config.yaml")) // #nosec G304 -- fixed path under the user's own home directory
	if err != nil {
		return ""
	}
	var parsed struct {
		Profiles []struct {
			CcachePath string `yaml:"ccache_path"`
		} `yaml:"profiles"`
	}
	if err := yaml.Unmarshal(data, &parsed); err != nil {
		return ""
	}
	for _, profile := range parsed.Profiles {
		if strings.TrimSpace(profile.CcachePath) != "" {
			return strings.TrimSpace(profile.CcachePath)
		}
	}
	return ""
}

func kerberosDetail() []string {
	ticketFile := kerberosCcacheFromKeepAlive()
	valid, summary, detail := kerberosTicketStatus(ticketFile)
	lines := []string{fmt.Sprintf("ticket (%s): %s", ticketFile, summary)}
	if !valid {
		lines = append(lines, "proxy auth falls back to Basic while this is invalid")
	}
	if !valid && strings.TrimSpace(detail) != "" {
		lines = append(lines, strings.TrimSpace(detail))
	}
	return lines
}

func (m tuiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		return m.routeKey(msg)
	case tea.WindowSizeMsg:
		return m.handleWindowSize(msg)
	case switchEventMsg:
		return m.handleSwitchEvent(msg)
	case logLoadedMsg:
		return m.handleLogLoaded(msg)
	case logFollowMsg:
		return m.handleLogFollow(msg)
	case refreshMsg:
		if msg.index >= 0 && msg.index < len(m.rows) {
			m.rows[msg.index].status = msg.status
			m.rows[msg.index].extra = msg.extra
		}
		return m, nil
	case headerRefreshMsg:
		m.headerLines = msg.lines
		return m, nil
	case actionResultMsg:
		return m.handleActionResult(msg)
	case tickMsg:
		cmds := make([]tea.Cmd, 0, len(m.rows)+2)
		for i := range m.rows {
			cmds = append(cmds, refreshRowCmd(m.cfg, i, m.rows[i]))
		}
		cmds = append(cmds, refreshHeaderCmd(m.cfg), tickCmd())
		return m, tea.Batch(cmds...)
	}
	return m, nil
}

// routeKey sends a keypress to whichever modal is open, or the list itself
// if none is. The three modals are mutually exclusive, so this is a simple
// priority chain rather than a flag combination to validate.
func (m tuiModel) routeKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case m.help.open:
		return m.handleHelpKey(msg)
	case m.form.open:
		return m.handleFormKey(msg)
	case m.chooser.open:
		return m.handleChooserKey(msg)
	case m.switcher.open:
		return m.handleSwitchKey(msg)
	case m.logs.open:
		return m.handleLogKey(msg)
	case m.detail.open:
		return m.handleDetailKey(msg)
	default:
		return m.handleKey(msg)
	}
}

func (m tuiModel) handleWindowSize(msg tea.WindowSizeMsg) (tea.Model, tea.Cmd) {
	m.width = msg.Width
	m.height = msg.Height
	m.logs.setSize(m.modalViewportSize())
	m.switcher.setSize(m.modalViewportSize())
	m.detail.setSize(m.modalViewportSize())
	m.ensureCursorVisible()
	return m, nil
}

func (m tuiModel) handleActionResult(msg actionResultMsg) (tea.Model, tea.Cmd) {
	row := m.rows[msg.index]
	if msg.err != nil {
		m.message = fmt.Sprintf("%s %s failed: %v", row.name, displayVerb(msg.verb), msg.err)
		m.messageIsErr = true
		return m, nil
	}
	m.message = fmt.Sprintf("%s: %s ok", row.name, displayVerb(msg.verb))
	m.messageIsErr = false
	return m, refreshRowCmd(m.cfg, msg.index, row)
}

// keyInterrupt is ctrl+c. Every modal binds it alongside its own close key,
// because a terminal user reaches for it out of habit and a TUI that ignores
// it looks hung.
const keyInterrupt = "ctrl+c"

// keyEscape is esc, bound as "go back one level" throughout: it closes a
// modal, answers a confirmation with no, and quits from the list.
const keyEscape = "esc"

// keyEnter opens the detail modal from the list, picks a context in the
// switch modal, and closes both once they've finished showing output.
const keyEnter = "enter"

// keyUp and keyDown are bound in every list the TUI has, alongside k and j.
const (
	keyUp   = "up"
	keyDown = "down"
)

func (m tuiModel) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// A pending confirmation swallows the next key, whatever it is: the
	// prompt asked a yes/no question, so treating an unrelated keystroke as
	// anything but "no" would defeat the point of asking.
	if m.pending != nil {
		return m.resolveConfirm(msg)
	}
	switch msg.String() {
	case "q", keyInterrupt, keyEscape:
		m.quitting = true
		return m, tea.Quit
	case keyUp, "k":
		return m.moveCursor(-1)
	case keyDown, "j":
		return m.moveCursor(1)
	case keyEnter:
		return m.openDetailModal()
	case "r":
		return m, m.refreshAllCmd()
	case "l":
		return m.openLogModal()
	case "S":
		return m.openSwitchModal()
	case "D":
		return m.openDaemonChooser()
	case "C":
		return m.openContextChooser()
	case "?":
		m.help.open = true
		m.help.scroll = 0
		return m, nil
	}
	// The action verbs as a table rather than six more cases: they differ only
	// in which verb they pass, and spelling that out six times is what pushed
	// this function past the complexity limit without adding any information.
	if verb, ok := actionKeys[msg.String()]; ok {
		return m.requestAction(verb)
	}
	return m, nil
}

// actionKeys maps a keystroke to the verb it performs on the selected row.
// Lower case for the everyday pair, upper for restart, matching the hint
// strip and the ? overlay.
var actionKeys = map[string]string{
	"s": actionStart,
	"h": actionStop,
	"R": actionRestart,
	"e": actionEnable,
	"d": actionDisable,
}

// moveCursor shifts the selected row by delta (±1), clamped to the row
// range, and keeps the scroll window following it.
func (m tuiModel) moveCursor(delta int) (tea.Model, tea.Cmd) {
	m.cursor = min(max(m.cursor+delta, 0), max(len(m.rows)-1, 0))
	m.ensureCursorVisible()
	return m, nil
}

// criticalDaemons carry this machine's DNS and outbound HTTP. Taking one
// down does not degrade the setup, it disconnects the machine - including
// the TUI's own ability to tell you what went wrong, and any remote session
// you might have used to put it back. They are therefore the rows where a
// destructive action asks first.
//
// Restart is not destructive in this sense: it ends with the daemon running.
// Only stop and disable leave it down, and disable additionally survives a
// reboot, which is how "the network broke and stayed broken" happens.
var criticalDaemons = map[string]bool{
	appAlpaca:  true,
	appUnbound: true,
}

// pendingAction is an action held back until the operator confirms it.
type pendingAction struct {
	verb  string
	index int
}

// requestAction runs verb, or - when it would disconnect the machine - parks
// it behind a y/n prompt first.
//
// This exists because the whole keymap is single-key and unmodified: the
// cursor starts on row 0, which is alpaca, so one stray keystroke on a
// freshly opened TUI used to be enough to stop the proxy every outbound
// connection goes through, with no confirmation and no undo once the network
// it just removed was the one you needed.
func (m tuiModel) requestAction(verb string) (tea.Model, tea.Cmd) {
	if !isDestructiveVerb(verb) || m.cursor >= len(m.rows) || !criticalDaemons[m.rows[m.cursor].name] {
		return m, m.actionCmd(verb)
	}
	row := m.rows[m.cursor]
	m.pending = &pendingAction{verb: verb, index: m.cursor}
	m.message = fmt.Sprintf(
		"%s %s? %s - press y to confirm, any other key to cancel",
		displayVerb(verb), row.name, criticalDaemonWarning(row.name),
	)
	m.messageIsErr = true
	return m, nil
}

func isDestructiveVerb(verb string) bool {
	return verb == actionStop || verb == actionDisable
}

// criticalDaemonWarning says what specifically breaks, rather than a generic
// "are you sure": the daemons fail in visibly different ways, and knowing
// which one you are about to lose is the point of the prompt.
func criticalDaemonWarning(name string) string {
	switch name {
	case appAlpaca:
		return "every proxied outbound connection on this machine goes through it"
	case appUnbound:
		return "it is this machine's resolver, so DNS stops"
	}
	return "it is required for network connectivity"
}

// resolveConfirm consumes the answer to a pending confirmation. Only a
// literal "y" proceeds; the cursor is restored to the row that was asked
// about, so a confirmation cannot be applied to a different daemon than the
// one named in the prompt.
func (m tuiModel) resolveConfirm(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	pending := *m.pending
	m.pending = nil
	if msg.String() != "y" {
		m.message = fmt.Sprintf("%s %s cancelled", displayVerb(pending.verb), m.rows[pending.index].name)
		m.messageIsErr = false
		return m, nil
	}
	m.cursor = pending.index
	m.message = ""
	m.messageIsErr = false
	return m, m.actionCmd(pending.verb)
}

// displayVerb is the wording the TUI uses for an action. The launchd verb
// stays "stop" everywhere it is a protocol value (config, systemDaemonActionCmd,
// launchdStop); "halt" is only what the operator reads, matching the h key.
func displayVerb(verb string) string {
	if verb == actionStop {
		return "halt"
	}
	return verb
}

func (m tuiModel) refreshAllCmd() tea.Cmd {
	cmds := make([]tea.Cmd, 0, len(m.rows)+1)
	for i := range m.rows {
		cmds = append(cmds, refreshRowCmd(m.cfg, i, m.rows[i]))
	}
	cmds = append(cmds, refreshHeaderCmd(m.cfg))
	return tea.Batch(cmds...)
}

// actionCmd dispatches verb (start/stop/restart/enable/disable) against the
// currently selected row. User-scoped agents run unprivileged and silently;
// system-scoped daemons need sudo, so the command runs interactively via
// tea.ExecProcess, which hands the real terminal to it (letting sudo prompt
// for a password) and suspends the TUI for the duration - unless the row
// configures an override command for verb (DaemonConfig.StartCommand etc.),
// in which case that runs instead; see systemDaemonActionCmd.
func (m tuiModel) actionCmd(verb string) tea.Cmd {
	index := m.cursor
	row := m.rows[index]
	fail := func(err error) tea.Cmd {
		return func() tea.Msg { return actionResultMsg{index: index, verb: verb, err: err} }
	}
	// enable/disable are launchd concepts and mean nothing without a label: a
	// label-less entry is a plain program, with no persisted override to set.
	if (verb == actionEnable || verb == actionDisable) && strings.TrimSpace(row.cfgDaemon.Label) == "" {
		return fail(fmt.Errorf("%s has no launchd label, so %s does not apply to it", row.name, verb))
	}
	// A system-scoped launchctl action may need a password, so it gets the
	// real terminal: tea.ExecProcess suspends the TUI, runs it, and resumes.
	// Everything else runs unprivileged in the background.
	if daemonActionNeedsTerminal(row.cfgDaemon, verb) {
		cmd, err := daemonActionExecCmd(row.name, row.cfgDaemon, verb)
		if err != nil {
			return fail(err)
		}
		return tea.ExecProcess(cmd, func(err error) tea.Msg {
			return actionResultMsg{index: index, verb: verb, err: err}
		})
	}
	return func() tea.Msg {
		err := runDaemonAction(row.name, row.cfgDaemon, verb, daemonActionInteractive)
		return actionResultMsg{index: index, verb: verb, err: err}
	}
}

// openLogModal opens the log viewer on the selected row. A row with no
// launchd label has nothing to look at, and one whose plist redirects
// neither stream (Homebrew's unbound logs to StandardIO) opens with a note
// saying so, rather than an empty pane the reader has to interpret.
func (m tuiModel) openLogModal() (tea.Model, tea.Cmd) {
	row := m.rows[m.cursor]
	if strings.TrimSpace(row.label) == "" {
		m.message = row.name + ": no launchd label configured, so no log to show"
		m.messageIsErr = true
		return m, nil
	}
	m.logs = logModal{
		open:     true,
		rowName:  row.name,
		sources:  daemonLogSources(row),
		viewport: newLogViewport(m.modalViewportSize()),
	}
	src, ok := m.logs.source()
	if !ok {
		m.logs.note = row.label + " declares no StandardOutPath or StandardErrorPath, so it writes no log file"
		return m, nil
	}
	return m, loadLogCmd(src)
}

// handleLogLoaded installs a finished read, unless it is stale: a load that
// lands after the modal closed, or after tab moved to the other file, would
// otherwise overwrite whatever is on screen now.
func (m tuiModel) handleLogLoaded(msg logLoadedMsg) (tea.Model, tea.Cmd) {
	src, ok := m.logs.source()
	if !m.logs.open || !ok || src.path != msg.path {
		return m, nil
	}
	m.logs.loadErr = msg.err
	m.logs.setContent(msg.lines)
	return m, nil
}

// handleLogFollow re-reads the followed log and schedules the next tick, as
// long as this tick still belongs to the live follow session.
func (m tuiModel) handleLogFollow(msg logFollowMsg) (tea.Model, tea.Cmd) {
	src, ok := m.logs.source()
	if !m.logs.open || !m.logs.follow || msg.seq != m.logs.seq || !ok {
		return m, nil
	}
	return m, tea.Batch(loadLogCmd(src), followCmd(msg.seq))
}

func (m tuiModel) handleLogKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case keyEscape, "q", "l", keyInterrupt:
		m.logs = logModal{}
		return m, nil
	case "tab", "shift+tab":
		if len(m.logs.sources) < 2 {
			return m, nil
		}
		step := 1
		if msg.String() == "shift+tab" {
			step = len(m.logs.sources) - 1
		}
		m.logs.active = (m.logs.active + step) % len(m.logs.sources)
		m.logs.loadErr = nil
		src, _ := m.logs.source()
		m.logs.setContent(nil)
		return m, loadLogCmd(src)
	case "f":
		m.logs.follow = !m.logs.follow
		src, ok := m.logs.source()
		if !m.logs.follow || !ok {
			return m, nil
		}
		m.logs.seq++
		return m, tea.Batch(loadLogCmd(src), followCmd(m.logs.seq))
	case "r":
		src, ok := m.logs.source()
		if !ok {
			return m, nil
		}
		return m, loadLogCmd(src)
	}
	var cmd tea.Cmd
	m.logs.viewport, cmd = m.logs.viewport.Update(msg)
	// Scrolling back through history is incompatible with being dragged to
	// the newest line every second, so reading away from the bottom turns
	// follow off rather than fighting it.
	if m.logs.follow && !m.logs.viewport.AtBottom() {
		m.logs.follow = false
	}
	return m, cmd
}
