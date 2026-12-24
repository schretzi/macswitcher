package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// daemonStatus is the point-in-time launchd state of one observed agent.
type daemonStatus struct {
	Label        string
	Scope        string
	PlistPath    string
	Installed    bool // plist file exists at the standard path for its scope
	Loaded       bool // bootstrapped into launchd (launchctl print succeeds)
	Running      bool // has a live pid right now
	PID          int
	StartedAt    time.Time // process start time, derived from the live pid
	Runs         int       // launchd "runs" counter: a proxy for restart count since load
	LastExitCode int
	Err          error // set when the daemon can't be inspected (e.g. not configured)
	// Probed records that Running came from the entry's own running_command
	// rather than from launchd, which is the only state a label-less entry can
	// have. The view needs to tell them apart: there is no pid, no runs
	// counter and no last exit code behind a probe, so rendering it as though
	// there were would invent three numbers.
	Probed bool
}

const (
	daemonScopeUser   = "user"
	daemonScopeSystem = "system"
)

var (
	pidPattern      = regexp.MustCompile(`(?m)^\s*pid = (\d+)`)
	runsPattern     = regexp.MustCompile(`(?m)^\s*runs = (\d+)`)
	lastExitPattern = regexp.MustCompile(`(?m)^\s*last exit code = (-?\d+)`)
)

// serviceDomain and runCommandOutput are defined in service.go and reused here.

// normalizeDaemonScope maps a config Scope value (case-insensitive, empty
// meaning the default) to one of daemonScopeUser or daemonScopeSystem.
func normalizeDaemonScope(scope string) string {
	if strings.EqualFold(strings.TrimSpace(scope), daemonScopeSystem) {
		return daemonScopeSystem
	}
	return daemonScopeUser
}

// agentDomain returns the launchctl domain for scope: "system" for a
// LaunchDaemon, or the current user's gui/<uid> domain for a LaunchAgent.
func agentDomain(scope string) string {
	if normalizeDaemonScope(scope) == daemonScopeSystem {
		return daemonScopeSystem
	}
	return serviceDomain()
}

// validateDaemonLabel rejects a label that would not be a single path element.
//
// A label is joined into a plist path and then handed to launchctl and plutil,
// so "../../../etc/something" would resolve outside the LaunchAgents and
// LaunchDaemons directories entirely. Labels come from the operator's own
// config rather than from untrusted input, so this is not a breach being
// closed - but a reverse-DNS label never contains a separator, the check costs
// one comparison, and a typo that silently reads a file somewhere else is a
// poor way to find that out.
func validateDaemonLabel(label string) error {
	trimmed := strings.TrimSpace(label)
	if trimmed == "" {
		return errors.New("launchd label is empty")
	}
	if trimmed != filepath.Base(trimmed) || trimmed == "." || trimmed == ".." {
		return fmt.Errorf("launchd label %q is not a single path element", label)
	}
	return nil
}

// agentPlistPath returns the standard plist path for label at scope:
// /Library/LaunchDaemons for "system", ~/Library/LaunchAgents for "user".
func agentPlistPath(scope, label string) (string, error) {
	if err := validateDaemonLabel(label); err != nil {
		return "", err
	}
	label = strings.TrimSpace(label)
	if normalizeDaemonScope(scope) == daemonScopeSystem {
		return filepath.Join("/Library", "LaunchDaemons", label+".plist"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", label+".plist"), nil
}

// inspectDaemon queries launchd (and, if running, the process table) for the
// current state of the launch agent/daemon identified by label at scope. An
// empty label means the daemon is not configured; a missing plist means it
// is not installed; neither is treated as a hard error by callers. Reading
// launchd state never requires elevated privileges, even for scope=system.
func inspectDaemon(label, scope string) daemonStatus {
	status := daemonStatus{Label: label, Scope: normalizeDaemonScope(scope)}
	if strings.TrimSpace(label) == "" {
		status.Err = errors.New("not configured")
		return status
	}
	if err := validateDaemonLabel(label); err != nil {
		status.Err = err
		return status
	}
	if plistPath, err := agentPlistPath(scope, label); err == nil {
		status.PlistPath = plistPath
		if _, err := os.Stat(plistPath); err == nil {
			status.Installed = true
		}
	}
	out, err := runCommandOutput("launchctl", "print", agentDomain(scope)+"/"+label)
	if err != nil {
		// Not bootstrapped (or unknown label): a normal, common state.
		return status
	}
	status.Loaded = true
	// Being known to launchd counts as installed, even when no plist was found
	// at the conventional path above: apple/container submits its jobs
	// programmatically, so com.apple.container.apiserver is running with no
	// file in ~/Library/LaunchAgents at all. Without this it would be reported
	// as "not installed" while visibly running.
	status.Installed = true
	status.Running = strings.Contains(out, "state = running")
	if m := pidPattern.FindStringSubmatch(out); m != nil {
		status.PID, _ = strconv.Atoi(m[1])
	}
	if m := runsPattern.FindStringSubmatch(out); m != nil {
		status.Runs, _ = strconv.Atoi(m[1])
	}
	if m := lastExitPattern.FindStringSubmatch(out); m != nil {
		status.LastExitCode, _ = strconv.Atoi(m[1])
	}
	if status.PID > 0 {
		if startedOut, err := runCommandOutput("ps", "-o", "lstart=", "-p", strconv.Itoa(status.PID)); err == nil {
			if t, err := time.ParseInLocation("Mon Jan _2 15:04:05 2006", strings.TrimSpace(startedOut), time.Local); err == nil {
				status.StartedAt = t
			}
		}
	}
	return status
}

// ---------------------------------------------------------------------------
// Performing an action on a daemon.
//
// One entry point, because the question "how do I start this thing" has one
// answer and it used to have three. The resolution order is:
//
//  1. an explicit argv command for the verb, if the entry configures one;
//  2. launchctl, if the entry has a label;
//  3. an error naming what is missing.
//
// Everything below exists to make step 2 good enough that step 1 is rarely
// needed. In a real config, fourteen of fifteen command overrides were
// working around this layer rather than describing their daemon:
//
//   - `sudo sh -c "launchctl ..."` made sudo match /bin/sh, so no sudoers
//     rule naming launchctl could ever apply and every system-scope action
//     prompted for a password. launchctl is now exec'd directly.
//   - bootstrap on a loaded job, and bootout on an unloaded one, were
//     reported as failures, so configs grew `|| true` guards. State decides
//     now, not the exit code - the same lesson internal/service learned from
//     "Bootstrap failed: 5: Input/output error", which is launchd's way of
//     saying "already loaded".
//   - restart was bootout+bootstrap, which is slower and racier than
//     `kickstart -k`; nearly every entry overrode it to say so.
//   - a RunAtLoad=false job cannot be started by bootstrap at all, which is
//     what Control: process is for.

// daemonActionMode says whether an action may stop and ask for a password.
type daemonActionMode int

const (
	// daemonActionInteractive is the TUI: the action owns the real
	// terminal, so sudo may prompt and a human is there to answer.
	daemonActionInteractive daemonActionMode = iota
	// daemonActionUnattended is a context switch: nobody is watching, so
	// sudo gets -n and fails fast rather than hanging the switch forever on
	// a prompt that will never be answered.
	daemonActionUnattended
)

// daemonActionRunner is the only path from a verb to launchd or to a
// configured command. A var, and the single seam the tests replace.
//
// That seam is not a convenience: the alpaca row takes its label from
// launchAgentService(), not from config, so it names macswitcher's own live
// agent whatever Config a test builds. A test that reached the real
// implementation used to `launchctl bootout` the operator's actual proxy -
// every `go test` run took the machine off the network, invisibly, because
// bootout succeeds. See main_test.go, which arms this with a panic.
var daemonActionRunner = execDaemonAction

// runDaemonAction performs verb on the entry named name.
func runDaemonAction(name string, cfg DaemonConfig, verb string, mode daemonActionMode) error {
	return daemonActionRunner(name, cfg, verb, mode)
}

func execDaemonAction(name string, cfg DaemonConfig, verb string, mode daemonActionMode) error {
	// A label-less entry that configures stop and start but neither restart
	// nor reload gets those from the pair. launchd needs no such help - it can
	// kickstart anything with a label - but a GUI application often has only
	// the two: Stream Deck is opened with `open -a` and quit with AppleScript,
	// and "restart" is honestly just both in order.
	if stop, start, ok := stopStartFallback(cfg, verb); ok {
		// Each half judged the same way as a standalone stop or start would
		// be, so a restart does not fail on a quit that in fact worked.
		if err := judgeByProbe(cfg, actionStop, runCommand(stop[0], stop[1:]...)); err != nil {
			return fmt.Errorf("%s stop (as part of %s): %w", name, verb, err)
		}
		return judgeByProbe(cfg, actionStart, runCommand(start[0], start[1:]...))
	}
	argv, judge, err := daemonActionPlan(name, cfg, verb, mode)
	if err != nil {
		return err
	}
	runErr := runCommand(argv[0], argv[1:]...)
	// A configured command is judged by its running_command, where there is
	// one, for the same reason launchctl is judged by `launchctl print`: the
	// exit code answers "did the command return cleanly", and the question is
	// "is the thing in the state I asked for".
	//
	// The case that forced this: `osascript -e 'tell application "X" to quit'`
	// routinely exits non-zero because the application dies before it can
	// reply. The app is gone - the stop worked - and macswitcher reported a
	// failure, which is the worst of both answers.
	if judge == nil {
		return judgeByProbe(cfg, verb, runErr)
	}
	// The exit code is advisory here; what the job actually ended up doing
	// decides. See the block comment above.
	return judge(runErr)
}

// stopStartFallback reports whether verb has to be performed as a stop
// followed by a start, and with which commands.
//
// Only for a label-less entry: one with a label can always be restarted
// directly, and substituting a slower, racier bootout/bootstrap pair for
// `kickstart -k` would be a downgrade.
func stopStartFallback(cfg DaemonConfig, verb string) (stop, start []string, ok bool) {
	if verb != actionRestart && verb != actionReload {
		return nil, nil, false
	}
	if strings.TrimSpace(cfg.Label) != "" || len(cfg.command(verb)) > 0 {
		return nil, nil, false
	}
	if len(cfg.Stop) == 0 || len(cfg.Start) == 0 {
		return nil, nil, false
	}
	return cfg.Stop, cfg.Start, true
}

// How long judgeByProbe gives a program to reach the state it was asked for.
// Short: this only ever runs after the command ALREADY failed, so it is a
// second opinion rather than a wait, and the TUI is blocked meanwhile.
var (
	probeSettleTimeout  = 3 * time.Second
	probeSettleInterval = 200 * time.Millisecond
)

// judgeByProbe gives a failed start or stop a second opinion from the entry's
// running_command, and returns nil if the state asked for was reached anyway.
//
// Only consulted when the command actually failed, so the ordinary path costs
// nothing. Only for start and stop, which are the verbs with an observable
// end state - "restarted" is not something a single probe can confirm.
func judgeByProbe(cfg DaemonConfig, verb string, runErr error) error {
	if runErr == nil {
		return nil
	}
	if strings.TrimSpace(cfg.RunningCommand) == "" {
		return runErr
	}
	var want bool
	switch verb {
	case actionStart:
		want = true
	case actionStop:
		want = false
	default:
		return runErr
	}
	deadline := time.Now().Add(probeSettleTimeout)
	for {
		if running, known := probeRunning(cfg); known && running == want {
			return nil
		}
		if !time.Now().Before(deadline) {
			return runErr
		}
		time.Sleep(probeSettleInterval)
	}
}

// daemonActionPlan resolves verb into the argv to run and, where the exit
// code cannot be trusted, a function that judges the outcome from the
// resulting launchd state instead.
func daemonActionPlan(
	name string, cfg DaemonConfig, verb string, mode daemonActionMode,
) (argv []string, judge func(error) error, err error) {
	if command := cfg.command(verb); len(command) > 0 {
		return command, nil, nil
	}
	label := strings.TrimSpace(cfg.Label)
	if label == "" {
		return nil, nil, fmt.Errorf(
			"%s has no %s command and no label: give it a label, or a %s: argv list",
			name, verb, verb,
		)
	}
	if err := validateDaemonLabel(label); err != nil {
		return nil, nil, err
	}
	launchctlArgs, judge, err := launchctlPlan(cfg, label, verb)
	if err != nil {
		return nil, nil, err
	}
	return append(sudoPrefix(cfg.Scope, mode), launchctlArgs...), judge, nil
}

// sudoPrefix is what a system-scoped action has to be run as. Empty for the
// user scope, which needs no privilege at all.
//
// `/bin/launchctl` spelled absolutely, and sudo exec'ing it directly rather
// than through a shell, so that a sudoers rule can name the real command. See
// DaemonConfig.Scope.
func sudoPrefix(scope string, mode daemonActionMode) []string {
	if normalizeDaemonScope(scope) != daemonScopeSystem {
		return nil
	}
	if mode == daemonActionUnattended {
		return []string{"sudo", "-n"}
	}
	return []string{"sudo"}
}

// launchctlBinary is named absolutely for the same reason as sudoPrefix: a
// sudoers rule matches the path, and PATH under launchd is minimal anyway.
const launchctlBinary = "/bin/launchctl"

// launchctlPlan builds the launchctl arguments for verb.
func launchctlPlan(cfg DaemonConfig, label, verb string) ([]string, func(error) error, error) {
	domain := agentDomain(cfg.Scope)
	target := domain + "/" + label

	// enable/disable are a persisted override on the label, independent of
	// Control and of whether the job is loaded at all.
	switch verb {
	case actionEnable:
		return []string{launchctlBinary, "enable", target}, nil, nil
	case actionDisable:
		return []string{launchctlBinary, "disable", target}, nil, nil
	case actionReload:
		// launchd has no reload; SIGHUP is the convention a daemon that
		// supports one listens for.
		return []string{launchctlBinary, "kill", "SIGHUP", target}, nil, nil
	}

	if normalizeControl(cfg.Control) == controlProcess {
		return processControlPlan(target, verb)
	}
	return jobControlPlan(cfg, label, target, verb)
}

// jobControlPlan is Control: job - bootstrap/bootout, acting on the job
// definition. The usual case, where loading a job is starting it.
func jobControlPlan(cfg DaemonConfig, label, target, verb string) ([]string, func(error) error, error) {
	plistPath, err := agentPlistPath(cfg.Scope, label)
	if err != nil {
		return nil, nil, err
	}
	switch verb {
	case actionStart:
		if _, err := os.Stat(plistPath); err != nil {
			return nil, nil, fmt.Errorf("launchd plist not found: %s", plistPath)
		}
		// Already loaded is success. launchd reports it as
		// "Bootstrap failed: 5: Input/output error", which reads like a disk
		// fault and is nothing of the sort.
		return []string{launchctlBinary, "bootstrap", agentDomain(cfg.Scope), plistPath},
			succeedIf(label, cfg.Scope, true), nil
	case actionStop:
		// Not loaded is success: a stop whose job is already down did what
		// was asked.
		return []string{launchctlBinary, "bootout", target},
			succeedIf(label, cfg.Scope, false), nil
	case actionRestart:
		// kickstart -k rather than bootout+bootstrap: one call, no window in
		// which the job is unloaded, and no race with KeepAlive respawning it
		// mid-teardown. It needs the job loaded, so a job that is down is
		// started instead.
		if !daemonLoaded(label, cfg.Scope) {
			return jobControlPlan(cfg, label, target, actionStart)
		}
		return []string{launchctlBinary, "kickstart", "-k", target}, nil, nil
	}
	return nil, nil, fmt.Errorf("unknown action %q", verb)
}

// processControlPlan is Control: process - kickstart/kill, acting on the
// process of a job that stays loaded.
//
// Required for RunAtLoad=false, where bootstrap registers the job and runs
// nothing: starting such a daemon with bootstrap looks like it worked and
// leaves the server down.
func processControlPlan(target, verb string) ([]string, func(error) error, error) {
	switch verb {
	case actionStart:
		return []string{launchctlBinary, "kickstart", target}, nil, nil
	case actionStop:
		// `launchctl kill` exits 3 ("No process to signal") for a job that is
		// loaded but idle, which is the ordinary stopped state for one of
		// these - not an error worth reporting.
		return []string{launchctlBinary, "kill", "SIGTERM", target}, ignoreNoSuchProcess, nil
	case actionRestart:
		return []string{launchctlBinary, "kickstart", "-k", target}, nil, nil
	}
	return nil, nil, fmt.Errorf("unknown action %q", verb)
}

// succeedIf turns "did the command exit 0" into "is the job in the state we
// asked for", which is the question that actually matters.
func succeedIf(label, scope string, wantLoaded bool) func(error) error {
	return func(runErr error) error {
		if runErr == nil {
			return nil
		}
		if daemonLoaded(label, scope) == wantLoaded {
			return nil
		}
		return runErr
	}
}

// ignoreNoSuchProcess swallows `launchctl kill`'s exit 3.
func ignoreNoSuchProcess(runErr error) error {
	if runErr == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) && exitErr.ExitCode() == launchctlNoSuchProcess {
		return nil
	}
	// runCommand wraps the error, so match the text too rather than relying on
	// the wrapped type surviving.
	if strings.Contains(runErr.Error(), "exit status 3") {
		return nil
	}
	return runErr
}

// launchctlNoSuchProcess is what `launchctl kill` exits with when the job is
// loaded but has no running process.
const launchctlNoSuchProcess = 3

// daemonLoaded reports whether launchd currently has the job registered.
// Reading launchd state needs no privilege, even for scope=system.
func daemonLoaded(label, scope string) bool {
	_, err := runCommandOutput("launchctl", "print", agentDomain(scope)+"/"+label)
	return err == nil
}

// daemonActionNeedsTerminal reports whether this action has to be handed the
// real terminal so sudo can prompt. Only a system-scoped launchctl action
// can: a configured command runs as the user, and so does anything in the
// gui domain.
func daemonActionNeedsTerminal(cfg DaemonConfig, verb string) bool {
	if len(cfg.command(verb)) > 0 {
		return false
	}
	return normalizeDaemonScope(cfg.Scope) == daemonScopeSystem
}

// daemonActionExecCmd builds the command for an action that the TUI runs
// through tea.ExecProcess, which suspends the TUI and hands over the terminal
// so sudo can prompt.
//
// No context and no timeout, deliberately: the returned command is started by
// tea.ExecProcess later, so a context.WithTimeout whose cancel is deferred
// here would fire before it ever runs - which made every system-scoped action
// fail instantly with "context canceled". A human typing a sudo password also
// takes longer than commandTimeout allows.
func daemonActionExecCmd(name string, cfg DaemonConfig, verb string) (*exec.Cmd, error) {
	argv, _, err := daemonActionPlan(name, cfg, verb, daemonActionInteractive)
	if err != nil {
		return nil, err
	}
	//nolint:noctx // see the comment above: tea.ExecProcess starts this, and sudo needs a human's time
	return exec.Command(argv[0], argv[1:]...), nil // #nosec G204 -- argv is launchctl with a validated label, or an operator-configured argv list from daemons config
}

// genericDetail runs a daemon's configured StatusCommand, if any, and
// returns its output split into lines - the fallback detail source for a
// daemon that has no built-in daemonKind (e.g. a new entry under daemons:
// with no Go-side support at all, like "kanata"'s `kanata --list`).
func genericDetail(cfg DaemonConfig) []string {
	if strings.TrimSpace(cfg.StatusCommand) == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "sh", "-c", cfg.StatusCommand).CombinedOutput() // #nosec G204 -- cfg.StatusCommand is operator-configured in daemons config, not untrusted input
	if err != nil {
		return []string{fmt.Sprintf("status_command failed: %v", err)}
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	result := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			result = append(result, line)
		}
	}
	return result
}

// probeRunning answers "is this up?" for an entry launchd knows nothing
// about, by running its RunningCommand and reading the exit code.
//
// Output is discarded: this is the one question with a yes/no answer, and
// mixing it with StatusCommand's detail is what made the two one field in the
// first draft - at which point neither could be relied on, since the useful
// status commands end in `|| echo stopped` and always succeed.
//
// Bounded by commandTimeout like everything else here, and it runs on every
// refresh - every 5 seconds - so prefer `pgrep` to anything that talks to a
// daemon over a socket.
func probeRunning(cfg DaemonConfig) (running, known bool) {
	command := strings.TrimSpace(cfg.RunningCommand)
	if command == "" {
		return false, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	err := exec.CommandContext(ctx, "sh", "-c", command).Run() // #nosec G204 -- running_command is operator-configured in daemons config, not untrusted input
	return err == nil, true
}

func expandTilde(path string) string {
	trimmed := strings.TrimSpace(path)
	if !strings.HasPrefix(trimmed, "~/") {
		return trimmed
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return trimmed
	}
	return filepath.Join(home, strings.TrimPrefix(trimmed, "~/"))
}

// kerberosTicketStatus summarizes the validity of a Kerberos credential
// cache file via klist. Missing and expired tickets are normal states for a
// status display, so they are returned as detail rather than hard errors.
func kerberosTicketStatus(ticketFile string) (valid bool, summary, detail string) {
	if strings.TrimSpace(ticketFile) == "" {
		return false, "not configured", "kerberoskeepalive has no profile with a ccache_path"
	}
	out, err := runCommandOutput("klist", "-c", expandTilde(ticketFile))
	if err != nil {
		detail = strings.TrimSpace(out)
		if detail == "" {
			detail = err.Error()
		}
		return false, "no valid ticket", detail
	}
	if strings.Contains(strings.ToLower(out), "expired") {
		return false, "expired", out
	}
	return true, "valid", out
}

var vpnInetPattern = regexp.MustCompile(`(?m)^\s*inet (\S+)`)

// vpnInterfaceStatus reports whether iface (e.g. "utun99") currently exists
// and has an IPv4 address, which is the actual signal that a VPN tunnel is
// up — a running supervisor process only means openconnect hasn't crashed,
// not that the tunnel negotiated successfully.
func vpnInterfaceStatus(iface string) (up bool, detail string) {
	out, err := runCommandOutput("ifconfig", iface)
	if err != nil {
		return false, fmt.Sprintf("interface %s not present", iface)
	}
	if m := vpnInetPattern.FindStringSubmatch(out); m != nil {
		return true, fmt.Sprintf("interface %s up, inet %s", iface, m[1])
	}
	return false, fmt.Sprintf("interface %s present but has no address", iface)
}

var (
	knownDaemonKeys = map[string]bool{
		appUnbound:            true,
		"kerberos_keep_alive": true,
	}
	// Kept in step with DaemonConfig by TestDaemonsConfigWarningListsEveryKnownField,
	// which reads the struct tags - a field added there and forgotten here
	// would otherwise be warned about as a typo.
	knownDaemonFields = map[string]bool{
		"label": true, "scope": true, "interface": true, "control": true,
		"status_command": true, "running_command": true,
		"start": true, "stop": true, "restart": true, "reload": true,
	}
)

// knownDaemonFieldList is the sorted field set, for the warning message.
func knownDaemonFieldList() string {
	fields := make([]string, 0, len(knownDaemonFields))
	for f := range knownDaemonFields {
		fields = append(fields, f)
	}
	sort.Strings(fields)
	return strings.Join(fields, ", ")
}

// daemonsConfigWarnings re-reads path's raw YAML looking for typos under the
// top-level daemons: block (a field other than the recognized ones, e.g.
// label/scope/status_command) that viper's non-strict decode would otherwise
// silently ignore, leaving that field zero-valued. Daemons is a map, so any
// daemon *name* is valid by construction - a name macswitcher has no built-in
// detail function still gets generic launchd status plus, if configured,
// status_command's output.
func daemonsConfigWarnings(path string) ([]string, error) {
	raw, err := os.ReadFile(path) // #nosec G304 -- path is the operator-provided config path, not untrusted input
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	daemonsRaw, ok := doc["daemons"]
	if !ok {
		return nil, nil
	}
	daemonsMap, ok := daemonsRaw.(map[string]any)
	if !ok {
		return []string{"daemons must be a mapping of daemon name to {label, scope, ...}"}, nil
	}
	var warnings []string
	for key, val := range daemonsMap {
		entry, ok := val.(map[string]any)
		if !ok {
			warnings = append(warnings, fmt.Sprintf("daemons.%s must be a mapping of {label, scope, ...}", key))
			continue
		}
		for field := range entry {
			if !knownDaemonFields[field] {
				warnings = append(warnings, fmt.Sprintf(
					"daemons.%s.%s is not a recognized field (expected one of %s); it will be ignored",
					key, field, knownDaemonFieldList(),
				))
			}
		}
	}
	sort.Strings(warnings)
	return warnings, nil
}
