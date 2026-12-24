package app

import (
	"strings"
	"testing"
)

// contextStartsTunnel decides whether unbound's upstreams may be rewritten
// before preflight runs (see switchContext). Only a context that brings up a
// tunnel depends on the OLD network's resolvers to reach its own gateway, so
// only that case must keep the old ordering.
//
// Keyed on the daemon's `interface:`, not on the name "vpn": the name was a
// convention nothing enforced, so a tunnel called anything else silently got
// the wrong order - which is the case "tunnel under another name" covers.
func TestContextStartsTunnel(t *testing.T) {
	t.Parallel()

	cfg := Config{Daemons: map[string]DaemonConfig{
		"vpn":                 {Label: "com.example.vpn", Interface: "utun99"},
		"tunneling":           {Label: "com.example.tunneling", Interface: "utun7"},
		"kerberos_keep_alive": {Label: "com.example.kka"},
		"vpnish":              {Label: "com.example.vpnish"},
	}}

	cases := []struct {
		name    string
		start   []string
		restart []string
		want    bool
	}{
		{name: "no apps", want: false},
		{name: "office-like", start: []string{"kerberos_keep_alive"}, want: false},
		{name: "tunnel started", start: []string{"vpn", "kerberos_keep_alive"}, want: true},
		{name: "tunnel under another name", start: []string{"tunneling"}, want: true},
		{name: "tunnel restarted counts too", restart: []string{"vpn"}, want: true},
		{name: "whitespace tolerated", start: []string{" vpn "}, want: true},
		{name: "similarly named non-tunnel", start: []string{"vpnish"}, want: false},
		{name: "unknown name", start: []string{"nope"}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := SwitchContext{Apps: LifecycleConfig{Start: tc.start, Restart: tc.restart}}
			if got := contextStartsTunnel(cfg, ctx); got != tc.want {
				t.Fatalf("contextStartsTunnel(start=%v restart=%v) = %v, want %v",
					tc.start, tc.restart, got, tc.want)
			}
		})
	}
}

// TestValidateDaemonReferences is what stops a context naming something it
// cannot actually act on. Before the two blocks merged there was no way to
// answer "can this be stopped?" at validation time, so the answer arrived as a
// switch that failed half way through.
func TestValidateDaemonReferences(t *testing.T) {
	t.Parallel()

	cfg := Config{Daemons: map[string]DaemonConfig{
		"vpn":       {Label: "com.example.vpn"},
		"docker":    {Start: []string{"open", "-a", "Docker"}, Stop: []string{"osascript", "-e", "quit"}},
		"startonly": {Start: []string{"open", "-a", "Thing"}},
	}}

	tests := []struct {
		name         string
		apps         LifecycleConfig
		wantCritical string
	}{
		{
			name: "a label can do every verb",
			apps: LifecycleConfig{Stop: []string{"vpn"}, Restart: []string{"vpn"}, Reload: []string{"vpn"}},
		},
		{
			name: "stop+start covers restart for a label-less entry",
			apps: LifecycleConfig{Restart: []string{"docker"}},
		},
		{
			name:         "undefined name",
			apps:         LifecycleConfig{Stop: []string{"ghost"}},
			wantCritical: "not defined under daemons",
		},
		{
			name:         "no label and no way to perform the verb",
			apps:         LifecycleConfig{Stop: []string{"startonly"}},
			wantCritical: "no way to stop it",
		},
		{
			name:         "restart with neither a command nor a stop/start pair",
			apps:         LifecycleConfig{Restart: []string{"startonly"}},
			wantCritical: "no way to restart it",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var warnings, critical []string
			validateDaemonReferences(cfg, "ctx", tt.apps, &warnings, &critical)
			joined := strings.Join(critical, "\n")
			if tt.wantCritical == "" {
				if len(critical) > 0 {
					t.Fatalf("unexpected critical findings: %s", joined)
				}
				return
			}
			if !strings.Contains(joined, tt.wantCritical) {
				t.Fatalf("critical = %q, want it to mention %q", joined, tt.wantCritical)
			}
		})
	}
}

// TestForwardUpstreamGap is finding 6 at the validation layer: a forward
// context that tells alpaca nothing about its upstream passes every other
// check, starts cleanly, and connects directly while the whole machine points
// at it. `config validate` has to call that critical, not a warning - there is
// no reading of such a config under which it does what it says.
func TestForwardUpstreamGap(t *testing.T) {
	t.Parallel()

	pacCommand := []string{"alpaca", "-l", "{{local_host}}", "-C", "{{pac_file}}"}
	fp := func() *ForwarderProxyConfig {
		return &ForwarderProxyConfig{ProxyServer: "proxy.example.com", Port: 8080, Username: "u"}
	}

	tests := []struct {
		name    string
		cfg     Config
		ctx     SwitchContext
		wantGap bool
	}{
		{
			name:    "forward with a pac_file is fine",
			cfg:     Config{Alpaca: AlpacaConfig{Command: pacCommand}},
			ctx:     SwitchContext{ProxyMode: ProxyModeForward, ForwarderProxy: &ForwarderProxyConfig{ProxyServer: "p", Port: 8080, PacFile: "https://wpad.example.com/proxy.pac"}},
			wantGap: false,
		},
		{
			name:    "forward with no pac_file and no token is the gap",
			cfg:     Config{Alpaca: AlpacaConfig{Command: pacCommand}},
			ctx:     SwitchContext{ProxyMode: ProxyModeForward, ForwarderProxy: fp()},
			wantGap: true,
		},
		{
			name:    "forward with {{upstream_proxy}} in the global command is fine",
			cfg:     Config{Alpaca: AlpacaConfig{Command: []string{"alpaca", "-x", "{{upstream_proxy}}"}}},
			ctx:     SwitchContext{ProxyMode: ProxyModeForward, ForwarderProxy: fp()},
			wantGap: false,
		},
		{
			name: "a context's own alpaca command is what counts",
			cfg:  Config{Alpaca: AlpacaConfig{Command: pacCommand}},
			ctx: SwitchContext{
				ProxyMode:      ProxyModeForward,
				ForwarderProxy: fp(),
				Alpaca:         &AlpacaConfig{Command: []string{"alpaca", "-x", "{{upstream_proxy}}"}},
			},
			wantGap: false,
		},
		{
			name:    "direct mode is never the gap",
			cfg:     Config{Alpaca: AlpacaConfig{Command: pacCommand}},
			ctx:     SwitchContext{ProxyMode: ProxyModeDirect, ForwarderProxy: fp()},
			wantGap: false,
		},
		{
			name:    "forward with no forwarder_proxy is reported elsewhere",
			cfg:     Config{Alpaca: AlpacaConfig{Command: pacCommand}},
			ctx:     SwitchContext{ProxyMode: ProxyModeForward},
			wantGap: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gap := forwardUpstreamGap(tt.cfg, tt.ctx)
			if (gap != "") != tt.wantGap {
				t.Errorf("forwardUpstreamGap() = %q, wantGap = %v", gap, tt.wantGap)
			}
		})
	}
}
