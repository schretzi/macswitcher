package app

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDscacheutilOutputHasAddress(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		out  string
		want bool
	}{
		{
			name: "ipv4 address present",
			out:  "name: google.com\nip_address: 142.251.110.113\n",
			want: true,
		},
		{
			name: "ipv6 address present",
			out:  "name: google.com\nipv6_address: 2a00:1450:4001:c15::8b\n",
			want: true,
		},
		{
			name: "no address (unresolvable host)",
			out:  "",
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := dscacheutilOutputHasAddress(tt.out); got != tt.want {
				t.Fatalf("dscacheutilOutputHasAddress(%q) = %v, want %v", tt.out, got, tt.want)
			}
		})
	}
}

func TestCheckDNSResolutionForwardModeRequiresProxyServer(t *testing.T) {
	t.Parallel()

	ctx := SwitchContext{
		ProxyMode:      ProxyModeForward,
		ForwarderProxy: &ForwarderProxyConfig{},
	}
	err := checkDNSResolution(ctx)
	if err == nil {
		t.Fatal("expected an error when forward mode has no proxy_server configured")
	}
}

// Which name proves DNS works is the whole point of dns.check_host: a network
// whose resolvers serve the intranet only cannot answer either default, so a
// context that sets it must have it used in preference to both.
func TestDNSCheckHost(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		ctx     SwitchContext
		want    string
		wantErr bool
	}{
		{
			name: "defaults to google.com",
			ctx:  SwitchContext{ProxyMode: ProxyModeDirect},
			want: "google.com",
		},
		{
			name: "forward mode uses the proxy's own hostname",
			ctx: SwitchContext{
				ProxyMode:      ProxyModeForward,
				ForwarderProxy: &ForwarderProxyConfig{ProxyServer: "proxy.example.com"},
			},
			want: "proxy.example.com",
		},
		{
			name: "check_host overrides the default",
			ctx: SwitchContext{
				ProxyMode: ProxyModeOff,
				DNS:       ContextDNSConfig{CheckHost: "intranet.example.com"},
			},
			want: "intranet.example.com",
		},
		{
			name: "check_host also overrides the forward proxy's hostname",
			ctx: SwitchContext{
				ProxyMode:      ProxyModeForward,
				ForwarderProxy: &ForwarderProxyConfig{ProxyServer: "proxy.example.com"},
				DNS:            ContextDNSConfig{CheckHost: "intranet.example.com"},
			},
			want: "intranet.example.com",
		},
		{
			name: "surrounding whitespace is not a value",
			ctx: SwitchContext{
				ProxyMode: ProxyModeDirect,
				DNS:       ContextDNSConfig{CheckHost: "   "},
			},
			want: "google.com",
		},
		{
			name: "forward mode without a proxy_server is an error",
			ctx: SwitchContext{
				ProxyMode:      ProxyModeForward,
				ForwarderProxy: &ForwarderProxyConfig{},
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := dnsCheckHost(tt.ctx)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("dnsCheckHost() = %q, want an error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("dnsCheckHost(): %v", err)
			}
			if got != tt.want {
				t.Errorf("dnsCheckHost() = %q, want %q", got, tt.want)
			}
		})
	}
}

// checkDNSResolution retries so that a forward context's VPN has time to bring
// its resolvers up. The retry must still give up: a name that never resolves
// has to end the switch rather than spin forever.
func TestCheckDNSResolutionGivesUpAfterTheTimeout(t *testing.T) {
	origTimeout, origPoll := dnsResolveTimeout, dnsResolvePollInterval
	dnsResolveTimeout, dnsResolvePollInterval = 50*time.Millisecond, time.Millisecond
	t.Cleanup(func() {
		dnsResolveTimeout, dnsResolvePollInterval = origTimeout, origPoll
	})

	// .invalid is reserved by RFC 2606 and cannot resolve anywhere.
	ctx := SwitchContext{
		ProxyMode:      ProxyModeForward,
		ForwarderProxy: &ForwarderProxyConfig{ProxyServer: "macswitcher-test.invalid"},
	}
	done := make(chan error, 1)
	go func() { done <- checkDNSResolution(ctx) }()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected an error for a name that cannot resolve")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("checkDNSResolution did not give up; the retry loop has no exit")
	}
}

// writeUnboundForwarders must never follow a symlink and rewrite whatever it
// points at - forwarders.conf can be a symlink into a config repository, and
// clobbering the repository's file instead of replacing the symlink would
// silently rewrite tracked, version-controlled content.
func TestWriteUnboundForwardersReplacesSymlink(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	target := filepath.Join(root, "repository-forwarders.conf")
	forwardersFile := filepath.Join(root, "conf.d", "forwarders.conf")
	targetContent := "forward-zone:\n  name: \".\"\n  forward-addr: 192.0.2.1\n"
	if err := os.WriteFile(target, []byte(targetContent), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Dir(forwardersFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, forwardersFile); err != nil {
		t.Fatal(err)
	}

	cfg := Config{Unbound: UnboundConfig{ForwardersFile: forwardersFile}}
	if err := writeUnboundForwarders(cfg, []string{"198.51.100.53"}); err != nil {
		t.Fatalf("writeUnboundForwarders() error = %v", err)
	}

	gotTarget, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotTarget) != targetContent {
		t.Fatalf("symlink target changed: got %q, want %q", gotTarget, targetContent)
	}
	info, err := os.Lstat(forwardersFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("forwarders file is still a symlink")
	}
	got, err := os.ReadFile(forwardersFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "forward-addr: 198.51.100.53") {
		t.Fatalf("forwarders file does not contain selected resolver: %q", got)
	}
}

// An empty forwarders_file means the machine has not opted into unbound.
func TestWriteUnboundForwardersRequiresConfiguredPath(t *testing.T) {
	t.Parallel()

	if err := writeUnboundForwarders(Config{}, []string{"9.9.9.9"}); err == nil {
		t.Fatal("expected an error when unbound.forwarders_file is empty")
	}
}

func TestCurrentUnboundForwarders(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "forwarders.conf")
	content := "forward-zone:\n  name: \".\"\n  forward-addr: 9.9.9.9\n  forward-addr: 1.1.1.1\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	got := currentUnboundForwarders(path)
	want := []string{"9.9.9.9", "1.1.1.1"}
	if !slices.Equal(got, want) {
		t.Errorf("currentUnboundForwarders() = %v, want %v", got, want)
	}

	if got := currentUnboundForwarders(""); got != nil {
		t.Errorf("currentUnboundForwarders(\"\") = %v, want nil", got)
	}
	if got := currentUnboundForwarders(filepath.Join(t.TempDir(), "missing.conf")); got != nil {
		t.Errorf("currentUnboundForwarders(missing) = %v, want nil", got)
	}
}

// syncUnboundForwarders is opt-in: skipped entirely when
// unbound.forwarders_file is empty, so a machine that has not configured
// unbound is never touched by it.
func TestSyncUnboundForwardersSkipsWhenUnset(t *testing.T) {
	t.Parallel()

	if err := syncUnboundForwarders(Config{}, []string{"9.9.9.9"}); err != nil {
		t.Fatalf("syncUnboundForwarders() error = %v", err)
	}
}

// syncUnboundForwarders rewrites unbound.forwarders_file with the context's
// upstream resolvers, which is what a context switch actually relies on to
// point DNS at the new network's resolvers.
func TestSyncUnboundForwardersWritesConfiguredPath(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "forwarders.conf")
	cfg := Config{Unbound: UnboundConfig{ForwardersFile: path}}
	if err := syncUnboundForwarders(cfg, []string{"9.9.9.9"}); err != nil {
		t.Fatalf("syncUnboundForwarders() error = %v", err)
	}

	got := currentUnboundForwarders(path)
	if want := []string{"9.9.9.9"}; !slices.Equal(got, want) {
		t.Errorf("unbound forwarders = %v, want %v", got, want)
	}
}

func TestSearchDomainArgs(t *testing.T) {
	tests := []struct {
		name    string
		domains []string
		want    []string
	}{
		{
			name:    "context search domains are applied in order",
			domains: []string{"branch.example", "corp.example"},
			want:    []string{"-setsearchdomains", "Wi-Fi", "branch.example", "corp.example"},
		},
		{
			// The important case: a context without search domains must
			// clear them, so a corporate suffix cannot outlive the context
			// that needed it and complete short names off-network.
			name:    "no search domains clears the list",
			domains: nil,
			want:    []string{"-setsearchdomains", "Wi-Fi", "Empty"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{
				CurrentContext: "ctx",
				Contexts: map[string]SwitchContext{
					"ctx": {DNS: ContextDNSConfig{SearchDomains: tt.domains}},
				},
			}
			got := searchDomainArgs(cfg, "Wi-Fi")
			if !slices.Equal(got, tt.want) {
				t.Errorf("searchDomainArgs() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSearchDomainArgsUnknownContextClears(t *testing.T) {
	cfg := Config{CurrentContext: "missing", Contexts: map[string]SwitchContext{}}
	want := []string{"-setsearchdomains", "Wi-Fi", "Empty"}
	if got := searchDomainArgs(cfg, "Wi-Fi"); !slices.Equal(got, want) {
		t.Errorf("searchDomainArgs() = %v, want %v", got, want)
	}
}

func TestProxyBypassDomains(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		noProxy []string
		want    []string
	}{
		{
			name:    "empty no_proxy still yields the macOS defaults",
			noProxy: nil,
			want:    []string{"*.local", "169.254/16"},
		},
		{
			// The regression this whole mechanism exists for: a browser under
			// VPN must reach the Gateway hosts directly.
			name:    "domain entries gain a wildcard as well as the bare name",
			noProxy: []string{"intra", ".intra.example.net"},
			want: []string{
				"*.local", "169.254/16",
				"intra", "*.intra",
				"intra.example.net", "*.intra.example.net",
			},
		},
		{
			name:    "addresses and CIDR blocks get no wildcard",
			noProxy: []string{"127.0.0.1", "::1", "10.0.0.0/8"},
			want: []string{
				"*.local", "169.254/16",
				"127.0.0.1", "::1", "10.0.0.0/8",
			},
		},
		{
			name:    "already wildcarded entries pass through once",
			noProxy: []string{"*.ts.net", "*.local"},
			want:    []string{"*.local", "169.254/16", "*.ts.net"},
		},
		{
			name:    "blank and bare-dot entries are dropped",
			noProxy: []string{"  ", ".", "*", " kubernetes "},
			want:    []string{"*.local", "169.254/16", "kubernetes", "*.kubernetes"},
		},
		{
			name:    "duplicates collapse",
			noProxy: []string{"intra", "intra", ".intra"},
			want:    []string{"*.local", "169.254/16", "intra", "*.intra"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := proxyBypassDomains(tc.noProxy)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("proxyBypassDomains(%q) = %q, want %q", tc.noProxy, got, tc.want)
			}
		})
	}
}

// TestContextResolversDoesNotMutateConfig is the aliasing bug: the fallback
// used to be written into ctx.DNS.Resolvers[0] through a shared backing array,
// so one call left the loaded Config permanently carrying a resolver the
// context never configured.
func TestContextResolversDoesNotMutateConfig(t *testing.T) {
	t.Parallel()

	configured := []string{"", "1.1.1.1"}
	cfg := Config{
		CurrentContext: "ctx",
		DNS:            DNSConfig{LocalResolver: "127.0.0.2"},
		Contexts: map[string]SwitchContext{
			"ctx": {DNS: ContextDNSConfig{Resolvers: configured}},
		},
	}

	got := contextResolvers(cfg)
	want := []string{loopbackResolver, "1.1.1.1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("contextResolvers() = %v, want %v", got, want)
	}
	if configured[0] != "" {
		t.Errorf("contextResolvers() wrote through into the config: resolvers[0] = %q", configured[0])
	}
	if cfg.Contexts["ctx"].DNS.Resolvers[0] != "" {
		t.Errorf("contextResolvers() mutated cfg.Contexts: %v", cfg.Contexts["ctx"].DNS.Resolvers)
	}
}

func TestContextResolversFallsBackToLocalResolver(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cfg  Config
		want []string
	}{
		{
			name: "context has none, local_resolver set",
			cfg: Config{
				CurrentContext: "ctx",
				DNS:            DNSConfig{LocalResolver: "127.0.0.9"},
				Contexts:       map[string]SwitchContext{"ctx": {}},
			},
			want: []string{"127.0.0.9"},
		},
		{
			name: "nothing configured at all",
			cfg: Config{
				CurrentContext: "ctx",
				Contexts:       map[string]SwitchContext{"ctx": {}},
			},
			want: []string{loopbackResolver},
		},
		{
			name: "unknown current context",
			cfg: Config{
				CurrentContext: "missing",
				DNS:            DNSConfig{LocalResolver: "127.0.0.3"},
				Contexts:       map[string]SwitchContext{"ctx": {}},
			},
			want: []string{"127.0.0.3"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := contextResolvers(tt.cfg); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("contextResolvers() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestWriteUnboundForwardersRejectsLineBreaks guards the one place network
// input reaches a root-owned resolver's configuration: one forwarder is one
// line, so a value carrying a newline would write further unbound directives.
func TestWriteUnboundForwardersRejectsLineBreaks(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "forwarders.conf")
	cfg := Config{Unbound: UnboundConfig{ForwardersFile: path}}

	err := writeUnboundForwarders(cfg, []string{"1.1.1.1", "9.9.9.9\n  module-config: \"validator iterator\""})
	if err == nil {
		t.Fatal("writeUnboundForwarders() = nil, want an error for a forwarder containing a newline")
	}
	if _, statErr := os.Stat(path); statErr == nil {
		t.Error("writeUnboundForwarders() wrote the file anyway; the rejection must happen before the write")
	}
}
