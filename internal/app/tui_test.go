package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeKeepAliveConfig drops a kerberoskeepalive config into a temporary HOME
// and points the process at it.
func writeKeepAliveConfig(t *testing.T, body string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if body == "" {
		return
	}
	dir := filepath.Join(home, ".config", "kerberoskeepalive")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

func TestKerberosCcacheFromKeepAlive(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "first profile with a ccache_path wins",
			body: "profiles:\n  - name: a\n    ccache_path: /tmp/a\n  - name: b\n    ccache_path: /tmp/b\n",
			want: "/tmp/a",
		},
		{
			// A profile may legitimately omit ccache_path and use the
			// system default; skipping it finds the one that does name a
			// file rather than returning empty.
			name: "profiles without a ccache_path are skipped",
			body: "profiles:\n  - name: a\n  - name: b\n    ccache_path: /tmp/b\n",
			want: "/tmp/b",
		},
		{
			name: "no profiles yields no path",
			body: "profiles: []\n",
			want: "",
		},
		{
			name: "missing config yields no path",
			body: "",
			want: "",
		},
		{
			// Must not panic or propagate: observe is a status screen, and a
			// broken foreign config is something to report, not crash on.
			name: "malformed yaml yields no path",
			body: "profiles: [oh dear\n",
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			writeKeepAliveConfig(t, tt.body)
			if got := kerberosCcacheFromKeepAlive(); got != tt.want {
				t.Errorf("kerberosCcacheFromKeepAlive() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestKerberosDetailUsesKeepAliveCcache covers the reported bug: observe read
// the ticket location from forwarder_proxy.ticket_file, which is a proxy
// credential rather than a ticket location, and reported "not configured"
// while KerberosKeepAlive was maintaining a perfectly valid ticket.
func TestKerberosDetailUsesKeepAliveCcache(t *testing.T) {
	writeKeepAliveConfig(t, "profiles:\n  - name: corp\n    ccache_path: /tmp/does-not-exist-ccache\n")
	lines := kerberosDetail()
	if len(lines) == 0 {
		t.Fatal("kerberosDetail() returned no lines")
	}
	if !contains(lines, "/tmp/does-not-exist-ccache") {
		t.Errorf("kerberosDetail() did not mention the keepalive ccache: %v", lines)
	}
	// The file does not exist, so the ticket is invalid - and that must be
	// reported as survivable, since alpaca still has Basic to fall back on.
	if !contains(lines, "falls back to Basic") {
		t.Errorf("kerberosDetail() did not mention the Basic fallback: %v", lines)
	}
}

// contains reports whether any line mentions substr.
func contains(lines []string, substr string) bool {
	for _, l := range lines {
		if strings.Contains(l, substr) {
			return true
		}
	}
	return false
}

func TestObserveHeaderLines(t *testing.T) {
	t.Run("missing context still returns the fixed line count", func(t *testing.T) {
		cfg := Config{CurrentContext: "ghost", Contexts: map[string]SwitchContext{}}
		lines := tuiHeaderLines(cfg)
		if len(lines) != tuiHeaderLineCount {
			t.Fatalf("tuiHeaderLines() = %d lines, want %d: %v", len(lines), tuiHeaderLineCount, lines)
		}
		if !contains(lines, "ghost") || !contains(lines, "not found") {
			t.Errorf("tuiHeaderLines() = %v, want it to flag the missing context", lines)
		}
	})

	t.Run("known context reports location, forwarders, and proxy mode", func(t *testing.T) {
		dir := t.TempDir()
		forwardersFile := filepath.Join(dir, "forwarders.conf")
		if err := os.WriteFile(forwardersFile, []byte("forward-addr: 1.1.1.1\nforward-addr: 9.9.9.9\n"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		cfg := Config{
			CurrentContext: "office",
			DNS:            DNSConfig{LocalResolver: "127.0.0.2"},
			Unbound:        UnboundConfig{ForwardersFile: forwardersFile},
			Contexts: map[string]SwitchContext{
				"office": {MacOSNetworkLocation: "Office", ProxyMode: ProxyModeOff},
			},
		}
		lines := tuiHeaderLines(cfg)
		if len(lines) != tuiHeaderLineCount {
			t.Fatalf("tuiHeaderLines() = %d lines, want %d: %v", len(lines), tuiHeaderLineCount, lines)
		}
		if !contains(lines, "office") || !contains(lines, "Office") {
			t.Errorf("tuiHeaderLines() = %v, want context name and location", lines)
		}
		if !contains(lines, "127.0.0.2") || !contains(lines, "1.1.1.1") || !contains(lines, "9.9.9.9") {
			t.Errorf("tuiHeaderLines() = %v, want resolver and forwarders", lines)
		}
		if !contains(lines, ProxyModeOff) {
			t.Errorf("tuiHeaderLines() = %v, want proxy mode", lines)
		}
	})

	t.Run("forward proxy mode names the upstream", func(t *testing.T) {
		cfg := Config{
			CurrentContext: "vpn",
			Contexts: map[string]SwitchContext{
				"vpn": {
					ProxyMode:      ProxyModeForward,
					ForwarderProxy: &ForwarderProxyConfig{ProxyServer: "proxy.example.com", Port: 3128},
				},
			},
		}
		lines := tuiHeaderLines(cfg)
		if !contains(lines, "proxy.example.com:3128") {
			t.Errorf("tuiHeaderLines() = %v, want the forward proxy host:port", lines)
		}
	})
}

func TestObserveRowsKeepCoreServicesAndSortConfiguredServices(t *testing.T) {
	cfg := Config{
		Daemons: map[string]DaemonConfig{
			appUnbound:               {Label: "sh.brew.unbound"},
			"kerberos_keep_alive":    {Label: "com.example.kerberos"},
			"tunneling":              {Label: "com.example.tunneling"},
			"privoxy":                {Label: "com.example.privoxy"},
			"optional-token-refresh": {Label: "com.example.token-refresh"},
		},
	}

	m := newTUIModel(cfg, "config.yaml")
	gotNames := make([]string, len(m.rows))
	gotKinds := make([]daemonKind, len(m.rows))
	for i, row := range m.rows {
		gotNames[i] = row.name
		gotKinds[i] = row.kind
	}

	wantNames := []string{
		appAlpaca,
		appUnbound,
		"kerberoskeepalive",
		"optional-token-refresh",
		"privoxy",
		"tunneling",
	}
	if strings.Join(gotNames, ",") != strings.Join(wantNames, ",") {
		t.Errorf("observe row names = %v, want %v", gotNames, wantNames)
	}
	for i := 3; i < len(gotKinds); i++ {
		if gotKinds[i] != daemonKindGeneric {
			t.Errorf("row %q kind = %v, want generic", gotNames[i], gotKinds[i])
		}
	}
}

func TestEnsureCursorVisibleKeepsCursorInWindow(t *testing.T) {
	rows := make([]daemonRow, 20)
	for i := range rows {
		rows[i] = daemonRow{name: fmt.Sprintf("row%d", i)}
	}
	// A terminal short enough that only a handful of rows fit, chosen well
	// below defaultTermHeight so the window is guaranteed to be smaller than
	// the full row count - the bug this guards against only shows up once
	// the list is actually taller than the screen.
	m := tuiModel{rows: rows, height: 15, width: defaultTermWidth}

	visible := m.visibleRowCount()
	if visible >= len(rows) {
		t.Fatalf("visibleRowCount() = %d, want fewer than %d rows so scrolling is exercised", visible, len(rows))
	}

	m.cursor = len(rows) - 1
	m.ensureCursorVisible()
	if m.cursor < m.listOffset || m.cursor >= m.listOffset+visible {
		t.Errorf("cursor %d not within visible window [%d, %d)", m.cursor, m.listOffset, m.listOffset+visible)
	}

	m.cursor = 0
	m.ensureCursorVisible()
	if m.listOffset != 0 {
		t.Errorf("listOffset = %d, want 0 once the cursor returns to the first row", m.listOffset)
	}
}

func TestDetailContentIncludesExtraLines(t *testing.T) {
	row := daemonRow{
		name:      "unbound",
		configKey: "unbound",
		label:     "com.example.unbound",
		scope:     daemonScopeUser,
		extra:     []string{"forwarders: 1.1.1.1, 9.9.9.9"},
	}
	content := detailContent(row)
	if !strings.Contains(content, "unbound") {
		t.Errorf("detailContent() = %q, want the row name", content)
	}
	if !strings.Contains(content, "daemons.unbound") {
		t.Errorf("detailContent() = %q, want the config key", content)
	}
	if !strings.Contains(content, "forwarders: 1.1.1.1, 9.9.9.9") {
		t.Errorf("detailContent() = %q, want the gathered extra line", content)
	}
}

func TestDetailContentWithoutExtraSaysSo(t *testing.T) {
	row := daemonRow{name: "kerberoskeepalive", configKey: "kerberos_keep_alive", label: "com.example.kerberos"}
	content := detailContent(row)
	if !strings.Contains(content, "no additional detail") {
		t.Errorf("detailContent() = %q, want a note that there is nothing more to show", content)
	}
}

// alignmentRows covers every shape a row can take, because the alignment bug
// only ever showed up on the shapes nobody had lined up side by side: a
// system-scoped row (whose "[system]" tag the width calculation had never
// seen) and a label-less one (which skipped the label column altogether).
func alignmentRows() []daemonRow {
	return []daemonRow{
		{name: "alpaca", label: "com.schretzi.macswitcher", status: daemonStatus{Installed: true, Loaded: true, Running: true, PID: 1}},
		{name: "unbound", label: "sh.brew.unbound", scope: daemonScopeSystem, status: daemonStatus{Installed: true, Loaded: true, Running: true, PID: 2}},
		{name: "kerberoskeepalive", label: "com.schretzi.kerberoskeepalive", status: daemonStatus{Installed: true, Loaded: true}},
		{name: "docker", cfgDaemon: DaemonConfig{Start: []string{"open"}}, status: daemonStatus{Probed: true, Running: true, Installed: true}},
		{name: "streamdeck", cfgDaemon: DaemonConfig{Start: []string{"open"}}},
		{name: "privoxy", label: "com.schretzi.privoxy"},
		{name: "kanata", label: "com.kanata.daemon", scope: daemonScopeSystem, status: daemonStatus{Installed: true}},
	}
}

// Every row's third column has to start in the same place. It did not: a
// "[system]" tag was prepended outside the padded label cell, pushing those
// rows nine columns right, and a label-less row skipped the cell entirely.
func TestRowSummaryColumnsLineUp(t *testing.T) {
	t.Parallel()

	m := tuiModel{rows: alignmentRows()}
	nameWidth, labelWidth := m.columnWidths()
	// The two columns plus their two-space gutters: where the state begins.
	wantStart := nameWidth + 2 + labelWidth + 2

	for _, row := range m.rows {
		line := stripANSI(renderRowSummary(row, nameWidth, labelWidth))
		runes := []rune(line)
		if len(runes) < wantStart {
			t.Errorf("%s: line is shorter than the two leading columns: %q", row.name, line)
			continue
		}
		// Everything before the state column is the two cells and their
		// padding, so the character at wantStart-1 must be a space and the one
		// at wantStart must not be.
		if runes[wantStart-1] != ' ' {
			t.Errorf("%s: no gutter before the state column: %q", row.name, line)
		}
		if runes[wantStart] == ' ' {
			t.Errorf("%s: state column starts late (extra padding): %q", row.name, line)
		}
	}
}

// The label column has to hold something for every row, including the ones
// launchd knows nothing about - that cell is what keeps the state column in
// line.
func TestRowLabelCell(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		row  daemonRow
		want string
	}{
		{name: "plain label", row: daemonRow{label: "com.example.x"}, want: "com.example.x"},
		{
			name: "system scope is tagged inside the cell",
			row:  daemonRow{label: "sh.brew.unbound", scope: daemonScopeSystem},
			want: "[system] sh.brew.unbound",
		},
		{name: "no label", row: daemonRow{name: "docker"}, want: "no launchd job"},
		{name: "blank label", row: daemonRow{label: "   "}, want: "no launchd job"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := rowLabelCell(tt.row); got != tt.want {
				t.Errorf("rowLabelCell() = %q, want %q", got, tt.want)
			}
		})
	}
}

// A label-less row reports what its running_command said, in the STATE
// column - not in the label column, where it briefly ended up.
func TestRenderProbedState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		row  daemonRow
		want string
	}{
		{name: "probed running", row: daemonRow{status: daemonStatus{Probed: true, Running: true}}, want: "running"},
		{name: "probed stopped", row: daemonRow{status: daemonStatus{Probed: true}}, want: "stopped"},
		{name: "never probed says how to fix that", row: daemonRow{}, want: "running_command"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := stripANSI(renderProbedState(tt.row)); !strings.Contains(got, tt.want) {
				t.Errorf("renderProbedState() = %q, want it to mention %q", got, tt.want)
			}
		})
	}
}

// stripANSI removes the escape sequences lipgloss adds, so a test can measure
// columns rather than bytes.
func stripANSI(s string) string {
	var b strings.Builder
	inEscape := false
	for _, r := range s {
		switch {
		case r == '\x1b':
			inEscape = true
		case inEscape:
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				inEscape = false
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
