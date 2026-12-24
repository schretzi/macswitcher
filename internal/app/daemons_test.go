package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExpandTilde(t *testing.T) {
	t.Parallel()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("os.UserHomeDir() error = %v", err)
	}

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "tilde prefix", in: "~/Library/Caches/tickets/work.krb5cc", want: filepath.Join(home, "Library/Caches/tickets/work.krb5cc")},
		{name: "absolute path unchanged", in: "/tmp/work.krb5cc", want: "/tmp/work.krb5cc"},
		{name: "trims whitespace", in: "  /tmp/work.krb5cc  ", want: "/tmp/work.krb5cc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := expandTilde(tt.in); got != tt.want {
				t.Fatalf("expandTilde(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestLaunchAgentPlistPath(t *testing.T) {
	t.Parallel()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("os.UserHomeDir() error = %v", err)
	}
	got, err := agentPlistPath(daemonScopeUser, "com.example.daemon")
	if err != nil {
		t.Fatalf("agentPlistPath() error = %v", err)
	}
	want := filepath.Join(home, "Library", "LaunchAgents", "com.example.daemon.plist")
	if got != want {
		t.Fatalf("agentPlistPath() = %q, want %q", got, want)
	}
}

func TestAgentPlistPathSystemScope(t *testing.T) {
	t.Parallel()

	got, err := agentPlistPath(daemonScopeSystem, "com.schretzi.unbound")
	if err != nil {
		t.Fatalf("agentPlistPath() error = %v", err)
	}
	want := filepath.Join("/Library", "LaunchDaemons", "com.schretzi.unbound.plist")
	if got != want {
		t.Fatalf("agentPlistPath() = %q, want %q", got, want)
	}
}

func TestInspectDaemonNotConfigured(t *testing.T) {
	t.Parallel()

	status := inspectDaemon("", daemonScopeUser)
	if status.Err == nil {
		t.Fatal("expected an error for an empty label")
	}
	if status.Installed || status.Loaded || status.Running {
		t.Fatalf("expected a zero-value status, got %#v", status)
	}
}

func TestInspectDaemonUnknownLabel(t *testing.T) {
	t.Parallel()

	status := inspectDaemon("com.schretzi.test-daemon-that-does-not-exist", daemonScopeUser)
	if status.Err != nil {
		t.Fatalf("unexpected error: %v", status.Err)
	}
	if status.Installed {
		t.Fatal("expected Installed = false for a label with no plist")
	}
	if status.Loaded || status.Running {
		t.Fatalf("expected an unloaded status, got %#v", status)
	}
}

func TestNormalizeDaemonScope(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want string
	}{
		{in: "", want: daemonScopeUser},
		{in: "user", want: daemonScopeUser},
		{in: "System", want: daemonScopeSystem},
		{in: "  system  ", want: daemonScopeSystem},
		{in: "bogus", want: daemonScopeUser},
	}
	for _, tt := range tests {
		if got := normalizeDaemonScope(tt.in); got != tt.want {
			t.Fatalf("normalizeDaemonScope(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestKerberosTicketStatusNotConfigured(t *testing.T) {
	t.Parallel()

	valid, summary, _ := kerberosTicketStatus("")
	if valid {
		t.Fatal("expected valid = false for an empty ticket_file")
	}
	if summary != "not configured" {
		t.Fatalf("summary = %q, want %q", summary, "not configured")
	}
}

func TestKerberosTicketStatusMissingFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	valid, summary, detail := kerberosTicketStatus(filepath.Join(dir, "missing.krb5cc"))
	if valid {
		t.Fatal("expected valid = false for a nonexistent ticket file")
	}
	if summary != "no valid ticket" {
		t.Fatalf("summary = %q, want %q", summary, "no valid ticket")
	}
	if detail == "" {
		t.Fatal("expected a non-empty detail message")
	}
}

func TestPidRunsLastExitPatterns(t *testing.T) {
	t.Parallel()

	sample := `gui/501/com.example.daemon = {
	active count = 1
	state = running

	pid = 12345
	runs = 7
	last exit code = 1
}
`
	if m := pidPattern.FindStringSubmatch(sample); m == nil || m[1] != "12345" {
		t.Fatalf("pidPattern match = %#v, want pid 12345", m)
	}
	if m := runsPattern.FindStringSubmatch(sample); m == nil || m[1] != "7" {
		t.Fatalf("runsPattern match = %#v, want runs 7", m)
	}
	if m := lastExitPattern.FindStringSubmatch(sample); m == nil || m[1] != "1" {
		t.Fatalf("lastExitPattern match = %#v, want last exit code 1", m)
	}
}

// A misspelt *field* is still a typo worth reporting: viper decodes it into
// nothing, so the daemon ends up with an empty label and is silently
// unmanaged. A misspelt daemon *name*, by contrast, is no longer an error -
// daemons is a map, and any name is a valid entry that gets generic launchd
// handling.
func TestDaemonsConfigWarningsCatchesTypos(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	body := `
daemons:
  kerberoskeepalive:
    lable: kerberoskeepalive
  omt:
    label: com.schretzi.omt
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}
	warnings, err := daemonsConfigWarnings(path)
	if err != nil {
		t.Fatalf("daemonsConfigWarnings() error = %v", err)
	}
	joined := strings.Join(warnings, "\n")
	if !strings.Contains(joined, "daemons.kerberoskeepalive.lable is not a recognized field") {
		t.Fatalf("expected a warning about the misspelt field, got: %v", warnings)
	}
	if !strings.Contains(joined, "label") {
		t.Fatalf("expected the warning to list the valid fields, got: %v", warnings)
	}
}

func TestDaemonsConfigWarningsCleanConfig(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	body := `
daemons:
  unbound:
    label: com.schretzi.unbound
    scope: system
  kerberos_keep_alive:
    label: com.example.kerberoskeepalive
  omt:
    label: com.schretzi.omt
  vpn:
    label: com.schretzi.corp-vpn
    interface: utun99
  tunneling:
    label: com.schretzi.tunneling
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}
	warnings, err := daemonsConfigWarnings(path)
	if err != nil {
		t.Fatalf("daemonsConfigWarnings() error = %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("expected no warnings for a valid daemons: block, got: %v", warnings)
	}
}

// The field warning used to hand-list the valid fields and drifted out of
// step with knownDaemonFields. An unknown daemon *name* is deliberately not
// warned about: daemons is a map, so a name macswitcher has no built-in
// detail function for is still observed and controllable.
func TestDaemonsConfigWarningListsEveryKnownField(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("daemons:\n  nosuchdaemon:\n    nosuchfield: x\n"), 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}
	warnings, err := daemonsConfigWarnings(path)
	if err != nil {
		t.Fatalf("daemonsConfigWarnings() error = %v", err)
	}
	joined := strings.Join(warnings, "\n")
	for field := range knownDaemonFields {
		if !strings.Contains(joined, field) {
			t.Errorf("warning does not mention the valid field %q: %v", field, warnings)
		}
	}
	if strings.Contains(joined, "is not a recognized daemon") {
		t.Errorf("an arbitrary daemon name should not warn: %v", warnings)
	}
}

// Every core daemon key must produce a row once it is configured. Any other
// map key is handled generically and tested separately.
func TestObserveHasARowForEveryConfiguredCoreDaemonKey(t *testing.T) {
	t.Parallel()

	daemons := make(map[string]DaemonConfig, len(knownDaemonKeys))
	for key := range knownDaemonKeys {
		daemons[key] = DaemonConfig{Label: "com.example." + key}
	}
	rows := newTUIModel(Config{Daemons: daemons}, "").rows
	haveRow := make(map[string]bool, len(rows))
	for _, r := range rows {
		haveRow[r.configKey] = true
	}
	for key := range knownDaemonKeys {
		if !haveRow[key] {
			t.Errorf("daemons.%s is configured but the TUI has no row for it", key)
		}
	}
}

// The other half, and the point of finding 1: a core key that is NOT
// configured must produce no row at all.
//
// The rows used to be built unconditionally, so a machine with no
// `daemons.unbound` carried a permanent "unbound  not configured (set
// daemons.unbound.label)" line - advertising a daemon that setup does not use,
// on a row that could not be started, stopped or inspected. Only alpaca
// survives an empty config, because its label is macswitcher's own.
func TestObserveHidesUnconfiguredDaemons(t *testing.T) {
	t.Parallel()

	rows := newTUIModel(Config{}, "").rows
	if len(rows) != 1 {
		names := make([]string, 0, len(rows))
		for _, r := range rows {
			names = append(names, r.name)
		}
		t.Fatalf("an empty config produced rows %v, want only %q", names, appAlpaca)
	}
	if rows[0].name != appAlpaca {
		t.Errorf("the surviving row is %q, want %q", rows[0].name, appAlpaca)
	}
}

// A label-less entry is configured, not unconfigured: Docker Desktop is no
// launchd job but is still worth a row, still runs its status_command, and is
// still actionable. An entry with neither a label nor a command is the only
// thing that vanishes.
func TestObserveKeepsLabellessButActionableDaemons(t *testing.T) {
	t.Parallel()

	cfg := Config{Daemons: map[string]DaemonConfig{
		"docker":      {Start: []string{"open", "-a", "Docker"}},
		"statusonly":  {StatusCommand: "echo hi"},
		"placeholder": {},
	}}
	rows := newTUIModel(cfg, "").rows
	have := make(map[string]bool, len(rows))
	for _, r := range rows {
		have[r.name] = true
	}
	for _, name := range []string{"docker", "statusonly"} {
		if !have[name] {
			t.Errorf("%s is actionable or observable but got no row", name)
		}
	}
	if have["placeholder"] {
		t.Error("an entry with neither a label nor any command should be hidden")
	}
}

func TestDaemonsConfigWarningsNoDaemonsBlock(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("local_proxy:\n  host: 127.0.0.1\n"), 0o600); err != nil {
		t.Fatalf("os.WriteFile() error = %v", err)
	}
	warnings, err := daemonsConfigWarnings(path)
	if err != nil {
		t.Fatalf("daemonsConfigWarnings() error = %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("expected no warnings when daemons: is absent, got: %v", warnings)
	}
}

func TestVPNInterfaceStatusMissingInterface(t *testing.T) {
	t.Parallel()

	up, detail := vpnInterfaceStatus("utun999999-does-not-exist")
	if up {
		t.Fatal("expected up = false for a nonexistent interface")
	}
	if detail == "" {
		t.Fatal("expected a non-empty detail message")
	}
}

func TestVPNInetPattern(t *testing.T) {
	t.Parallel()

	sample := `utun99: flags=8051<UP,POINTOPOINT,RUNNING,MULTICAST> mtu 1400
	inet 10.1.2.3 --> 10.1.2.3 netmask 0xffffff00
`
	m := vpnInetPattern.FindStringSubmatch(sample)
	if m == nil || m[1] != "10.1.2.3" {
		t.Fatalf("vpnInetPattern match = %#v, want inet 10.1.2.3", m)
	}
}

// TestValidateDaemonLabelRejectsPathElements keeps a config label a single
// path element. The label is joined into a plist path and handed to launchctl
// and plutil, so a separator in it would resolve outside LaunchAgents and
// LaunchDaemons entirely. Config is operator-controlled, so this is a typo
// guard rather than a breach - but silently reading a file somewhere else is a
// poor way to discover the typo.
func TestValidateDaemonLabelRejectsPathElements(t *testing.T) {
	t.Parallel()

	valid := []string{"com.schretzi.macswitcher", "sh.brew.unbound", "com.apple.container.apiserver"}
	for _, label := range valid {
		t.Run("valid/"+label, func(t *testing.T) {
			t.Parallel()
			if err := validateDaemonLabel(label); err != nil {
				t.Errorf("validateDaemonLabel(%q) = %v, want nil", label, err)
			}
		})
	}

	invalid := []string{
		"",
		"   ",
		"../../../etc/sudoers.d/macswitcher",
		"com.schretzi/../../evil",
		"sub/dir",
		".",
		"..",
	}
	for _, label := range invalid {
		t.Run("invalid/"+label, func(t *testing.T) {
			t.Parallel()
			if err := validateDaemonLabel(label); err == nil {
				t.Errorf("validateDaemonLabel(%q) = nil, want an error", label)
			}
		})
	}
}

// TestAgentPlistPathRejectsTraversal is the same rule where it matters: the
// path must never escape the directory it names.
func TestAgentPlistPathRejectsTraversal(t *testing.T) {
	t.Parallel()

	for _, scope := range []string{daemonScopeUser, daemonScopeSystem} {
		t.Run(scope, func(t *testing.T) {
			t.Parallel()
			got, err := agentPlistPath(scope, "../../../tmp/evil")
			if err == nil {
				t.Fatalf("agentPlistPath(%q, traversal) = %q, want an error", scope, got)
			}
		})
	}
}

// A label-less entry has no launchd state, so running_command is the only
// thing that can say whether it is up - which is what Docker Desktop and
// Stream Deck were missing.
func TestProbeRunning(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		cfg         DaemonConfig
		wantRunning bool
		wantKnown   bool
	}{
		{name: "no command means no answer", cfg: DaemonConfig{}},
		{
			name:        "exit 0 is running",
			cfg:         DaemonConfig{RunningCommand: "true"},
			wantRunning: true, wantKnown: true,
		},
		{
			name:      "a non-zero exit is stopped, not an error",
			cfg:       DaemonConfig{RunningCommand: "false"},
			wantKnown: true,
		},
		{
			name:      "a pipeline works, since it runs through sh",
			cfg:       DaemonConfig{RunningCommand: "echo x | grep -q y"},
			wantKnown: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			running, known := probeRunning(tt.cfg)
			if running != tt.wantRunning || known != tt.wantKnown {
				t.Errorf("probeRunning() = (%v, %v), want (%v, %v)",
					running, known, tt.wantRunning, tt.wantKnown)
			}
		})
	}
}

// An entry carrying nothing but a running_command is still worth a row: it can
// be reported on, even if it cannot be acted on.
func TestRunningCommandAloneCountsAsConfigured(t *testing.T) {
	t.Parallel()

	if !(DaemonConfig{RunningCommand: "true"}).configured() {
		t.Error("an entry with only a running_command was treated as unconfigured")
	}
}

// shrinkProbeSettle keeps a test that exercises the give-up path quick.
func shrinkProbeSettle(t *testing.T) {
	t.Helper()
	origTimeout, origInterval := probeSettleTimeout, probeSettleInterval
	probeSettleTimeout, probeSettleInterval = 30*time.Millisecond, time.Millisecond
	t.Cleanup(func() { probeSettleTimeout, probeSettleInterval = origTimeout, origInterval })
}

// The case this exists for: `osascript -e 'tell application "X" to quit'`
// routinely exits non-zero because the application dies before it can reply.
// The app is gone, so the stop worked - reporting it as a failure is the worst
// of both answers.
func TestJudgeByProbeAcceptsAStopThatWorkedAnyway(t *testing.T) {
	shrinkProbeSettle(t)

	cfg := DaemonConfig{
		Stop: []string{"false"},
		// Exit 1 means "not running", which is what a quit leaves behind.
		RunningCommand: "false",
	}
	if err := judgeByProbe(cfg, actionStop, errors.New("exit status 1")); err != nil {
		t.Errorf("judgeByProbe() = %v, want nil - the probe says it is stopped", err)
	}
}

// And the converse: a stop that genuinely did not stop anything still fails.
func TestJudgeByProbeKeepsARealFailure(t *testing.T) {
	shrinkProbeSettle(t)

	cfg := DaemonConfig{RunningCommand: "true"} // still running
	err := judgeByProbe(cfg, actionStop, errors.New("exit status 1"))
	if err == nil {
		t.Error("judgeByProbe() = nil, but the probe still reports it running")
	}
}

func TestJudgeByProbeBoundaries(t *testing.T) {
	shrinkProbeSettle(t)

	boom := errors.New("exit status 1")
	tests := []struct {
		name    string
		cfg     DaemonConfig
		verb    string
		runErr  error
		wantNil bool
	}{
		{name: "a clean run needs no second opinion", cfg: DaemonConfig{RunningCommand: "false"}, verb: actionStop, runErr: nil, wantNil: true},
		{name: "without a running_command there is nothing to ask", cfg: DaemonConfig{}, verb: actionStop, runErr: boom},
		{name: "restart has no single end state to check", cfg: DaemonConfig{RunningCommand: "true"}, verb: actionRestart, runErr: boom},
		{name: "a start that did start is accepted", cfg: DaemonConfig{RunningCommand: "true"}, verb: actionStart, runErr: boom, wantNil: true},
		{name: "a start that did not start still fails", cfg: DaemonConfig{RunningCommand: "false"}, verb: actionStart, runErr: boom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := judgeByProbe(tt.cfg, tt.verb, tt.runErr)
			if (err == nil) != tt.wantNil {
				t.Errorf("judgeByProbe() = %v, wantNil = %v", err, tt.wantNil)
			}
		})
	}
}

// A failing command has to say WHY. It used to surface as nothing but
// "exit status 1", which is the whole of what an operator saw in the TUI.
func TestRunCommandIncludesTheCommandsOwnOutput(t *testing.T) {
	t.Parallel()

	err := runCommand("sh", "-c", "echo 'the thing went wrong' >&2; exit 1")
	if err == nil {
		t.Fatal("runCommand() = nil for a command that exited 1")
	}
	if !strings.Contains(err.Error(), "the thing went wrong") {
		t.Errorf("error = %q, want it to quote the command's own message", err)
	}
}

func TestTruncateOutput(t *testing.T) {
	t.Parallel()

	if got := truncateOutput("line one\nline two"); got != "line one line two" {
		t.Errorf("truncateOutput() = %q, want the newline folded to a space", got)
	}
	long := strings.Repeat("x", maxCommandOutputInError+50)
	got := truncateOutput(long)
	if len(got) > maxCommandOutputInError+3 {
		t.Errorf("truncateOutput() returned %d chars, want it capped", len(got))
	}
	if !strings.HasSuffix(got, "...") {
		t.Errorf("truncateOutput() = %q, want a visible truncation marker", got)
	}
}
