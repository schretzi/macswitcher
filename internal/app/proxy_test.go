package app

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// stubKeychain replaces the Keychain lookup for the duration of one test.
func stubKeychain(t *testing.T, password string, err error) {
	t.Helper()
	orig := keychainPasswordGet
	keychainPasswordGet = func(_, _ string) (string, error) { return password, err }
	t.Cleanup(func() { keychainPasswordGet = orig })
}

func forwardCfg(fp *ForwarderProxyConfig, mode string) Config {
	return Config{
		CurrentContext: "ctx",
		Contexts: map[string]SwitchContext{
			"ctx": {ProxyMode: mode, ForwarderProxy: fp},
		},
	}
}

func basicCred(env []string) (string, bool) {
	for _, e := range env {
		if after, ok := strings.CutPrefix(e, "BASIC_CREDENTIALS="); ok {
			return after, true
		}
	}
	return "", false
}

func envValue(env []string, name string) (string, bool) {
	for _, e := range env {
		if after, ok := strings.CutPrefix(e, name+"="); ok {
			return after, true
		}
	}
	return "", false
}

// TestProxyEnvSuppliesBasicCredentials is the fallback the whole change is
// for: without it, a context whose Kerberos ticket is missing has no
// authentication method left and every request through the proxy fails.
func TestProxyEnvSuppliesBasicCredentials(t *testing.T) {
	stubKeychain(t, "s3cret", nil)
	cfg := forwardCfg(&ForwarderProxyConfig{
		ProxyServer:             "proxy.example.com",
		Port:                    8080,
		Username:                "user",
		PasswordKeychainService: "Corp AD User",
	}, "forward")

	env, err := proxyEnv(cfg)
	if err != nil {
		t.Fatalf("proxyEnv() error = %v", err)
	}
	got, ok := basicCred(env)
	if !ok {
		t.Fatal("BASIC_CREDENTIALS not set")
	}
	if want := "user:s3cret"; got != want {
		t.Errorf("BASIC_CREDENTIALS = %q, want %q", got, want)
	}
}

func TestProxyEnvUsesKerberosKeepAliveCache(t *testing.T) {
	writeKeepAliveConfig(t, "profiles:\n  - name: corp\n    ccache_path: /tmp/krb5cc-corp\n")
	t.Setenv("KRB5CCNAME", "API:interactive-cache")
	stubKeychain(t, "s3cret", nil)

	env, err := proxyEnv(forwardCfg(&ForwarderProxyConfig{
		ProxyServer: "proxy.example.com", Port: 8080, Username: "u", PasswordKeychainService: "s",
	}, ProxyModeForward))
	if err != nil {
		t.Fatalf("proxyEnv() error = %v", err)
	}
	if got, ok := envValue(env, "KRB5CCNAME"); !ok || got != "FILE:/tmp/krb5cc-corp" {
		t.Errorf("KRB5CCNAME = %q, present=%v; want FILE:/tmp/krb5cc-corp", got, ok)
	}
}

func TestProxyEnvOmitsCredentialsWhenNotForwarding(t *testing.T) {
	// Would panic the stub if consulted; not being consulted is the point.
	stubKeychain(t, "s3cret", nil)
	tests := []struct {
		name string
		mode string
		fp   *ForwarderProxyConfig
	}{
		{
			// Nothing to authenticate to: alpaca talks to the filter proxy
			// or straight out, and a password in the environment would be
			// exposure without purpose.
			name: "direct mode",
			mode: "direct",
			fp:   &ForwarderProxyConfig{ProxyServer: "p", Port: 8080, Username: "u", PasswordKeychainService: "s"},
		},
		{
			name: "forward mode without a forwarder_proxy",
			mode: "forward",
			fp:   nil,
		},
		{
			name: "forward mode without a username",
			mode: "forward",
			fp:   &ForwarderProxyConfig{ProxyServer: "p", Port: 8080, PasswordKeychainService: "s"},
		},
		{
			name: "forward mode without a keychain service",
			mode: "forward",
			fp:   &ForwarderProxyConfig{ProxyServer: "p", Port: 8080, Username: "u"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env, err := proxyEnv(forwardCfg(tt.fp, tt.mode))
			if err != nil {
				t.Fatalf("proxyEnv() error = %v", err)
			}
			if cred, ok := basicCred(env); ok {
				t.Errorf("BASIC_CREDENTIALS unexpectedly set to %q", cred)
			}
		})
	}
}

// TestProxyEnvFailsLoudlyOnKeychainError: a Keychain that cannot be read is
// the operator's problem to fix, and starting a proxy that will reject every
// request hides it.
func TestProxyEnvFailsLoudlyOnKeychainError(t *testing.T) {
	stubKeychain(t, "", errors.New("keychain locked"))
	cfg := forwardCfg(&ForwarderProxyConfig{
		ProxyServer: "p", Port: 8080, Username: "u", PasswordKeychainService: "s",
	}, "forward")
	if _, err := proxyEnv(cfg); err == nil {
		t.Fatal("proxyEnv() error = nil, want the Keychain failure surfaced")
	}
}

// alpacaCmdCfg is forwardCfg plus a global alpaca command, which is what
// buildProxyCommand actually expands.
func alpacaCmdCfg(fp *ForwarderProxyConfig, mode string, command ...string) Config {
	cfg := forwardCfg(fp, mode)
	cfg.LocalProxy = LocalProxyConfig{Host: "127.0.0.1", Port: 3128}
	cfg.Alpaca = AlpacaConfig{Enabled: true, Command: command}
	return cfg
}

// TestBuildProxyCommandDropsFlagWithItsValue is the bug this guards: dropping
// a placeholder that expanded to nothing while KEEPING its flag leaves a bare
// `-C` that then eats the next argument as its value. In a direct context
// (where every forwarder_proxy field is the zero value) that turned
// `-C {{pac_file}} -p {{local_port}}` into `-C -p 3128`, i.e. alpaca reading
// its own listen port as the name of a PAC file.
func TestBuildProxyCommandDropsFlagWithItsValue(t *testing.T) {
	t.Parallel()

	cfg := alpacaCmdCfg(nil, ProxyModeDirect,
		"alpaca", "-C", placeholderPACFile, "-p", placeholderLocalPort, "-l", placeholderLocalHost)

	got, err := buildProxyCommand(cfg, cfg.Alpaca)
	if err != nil {
		t.Fatalf("buildProxyCommand() error = %v", err)
	}
	want := []string{"alpaca", "-p", "3128", "-l", "127.0.0.1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("buildProxyCommand() = %v, want %v", got, want)
	}
	for i, arg := range got {
		if arg == "-C" {
			t.Fatalf("-C survived at index %d with no PAC file: %v", i, got)
		}
	}
}

// TestBuildProxyCommandDropsEmptyForwarderFlags covers the same rule for the
// forwarder placeholders, which are all zero-valued in a direct context.
// {{proxy_port}} is the interesting one: as strconv.Itoa(0) it used to expand
// to the literal "0" and survive the pruning as a plausible-looking port.
func TestBuildProxyCommandDropsEmptyForwarderFlags(t *testing.T) {
	t.Parallel()

	cfg := alpacaCmdCfg(nil, ProxyModeDirect,
		"alpaca", "-l", placeholderLocalHost, "-x", "{{proxy_server}}", "-P", "{{proxy_port}}", "-u", "{{username}}")

	got, err := buildProxyCommand(cfg, cfg.Alpaca)
	if err != nil {
		t.Fatalf("buildProxyCommand() error = %v", err)
	}
	want := []string{"alpaca", "-l", "127.0.0.1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("buildProxyCommand() = %v, want %v", got, want)
	}
}

// TestBuildProxyCommandSubstitutionIsDeterministic pins the single-pass
// replacer. With a map and ReplaceAll per key, a substituted VALUE containing
// another key's token was itself rewritten, and which keys had already run
// depended on Go's map iteration order - so the same config produced different
// command lines across runs.
func TestBuildProxyCommandSubstitutionIsDeterministic(t *testing.T) {
	t.Parallel()

	// A username that literally spells another placeholder. Contrived, but it
	// is the shape that made the old code order-dependent.
	fp := &ForwarderProxyConfig{
		ProxyServer:             "proxy.example.com",
		Port:                    8080,
		Username:                "{{proxy_server}}",
		PasswordKeychainService: "svc",
		PacFile:                 "https://wpad.example.com/proxy.pac",
	}
	cfg := alpacaCmdCfg(fp, ProxyModeForward,
		"alpaca", "-u", "{{username}}", "-C", placeholderPACFile)

	first, err := buildProxyCommand(cfg, cfg.Alpaca)
	if err != nil {
		t.Fatalf("buildProxyCommand() error = %v", err)
	}
	if got := first[2]; got != "{{proxy_server}}" {
		t.Fatalf("username was rewritten by a later key: got %q, want the literal value", got)
	}
	for i := range 50 {
		again, err := buildProxyCommand(cfg, cfg.Alpaca)
		if err != nil {
			t.Fatalf("buildProxyCommand() run %d error = %v", i, err)
		}
		if !reflect.DeepEqual(first, again) {
			t.Fatalf("run %d differs:\n first = %v\n again = %v", i, first, again)
		}
	}
}

// TestBuildProxyCommandCarriesNoPassword locks in that no placeholder puts a
// credential into argv. The command line is echoed into the startup banner,
// which lands in ~/Library/Logs/macswitcher.log and from there in any
// diagnostic snapshot - a bundle made to be attached to a message.
func TestBuildProxyCommandCarriesNoPassword(t *testing.T) {
	t.Parallel()

	fp := &ForwarderProxyConfig{
		ProxyServer:             "proxy.example.com",
		Port:                    8080,
		Username:                "user",
		PasswordKeychainService: "svc",
		PacFile:                 "https://wpad.example.com/proxy.pac",
	}
	// Every token a config might still name, including the two that were
	// removed - those must now pass through untouched rather than expand.
	cfg := alpacaCmdCfg(fp, ProxyModeForward, "alpaca",
		"-C", placeholderPACFile, "-u", "{{username}}", "-x", "{{upstream_proxy}}")

	got, err := buildProxyCommand(cfg, cfg.Alpaca)
	if err != nil {
		t.Fatalf("buildProxyCommand() error = %v", err)
	}
	joined := strings.Join(got, " ")
	for _, forbidden := range []string{"{{password}}", "{{upstream_url}}"} {
		if strings.Contains(joined, forbidden) {
			t.Errorf("removed placeholder %s is still substituted: %q", forbidden, joined)
		}
	}
	if strings.Contains(joined, "@") {
		t.Errorf("command line contains URL userinfo: %q", joined)
	}
}

// TestBuildProxyCommandRefusesForwardWithoutUpstream is finding 6: a forward
// context with no PAC and no {{upstream_proxy}} gave alpaca nothing but its
// listen address, so it connected DIRECTLY while the system, the shell, Docker
// and launchd all pointed at it and PROXY_STATE read "on". Corporate traffic
// left outside the proxy and nothing anywhere said so, which is why the proxy
// now refuses to start at all.
func TestBuildProxyCommandRefusesForwardWithoutUpstream(t *testing.T) {
	t.Parallel()

	fp := &ForwarderProxyConfig{
		ProxyServer:             "proxy.example.com",
		Port:                    8080,
		Username:                "user",
		PasswordKeychainService: "svc",
		// No PacFile - this is the whole point.
	}
	cfg := alpacaCmdCfg(fp, ProxyModeForward,
		"alpaca", "-l", placeholderLocalHost, "-p", placeholderLocalPort, "-C", placeholderPACFile)

	got, err := buildProxyCommand(cfg, cfg.Alpaca)
	if err == nil {
		t.Fatalf("buildProxyCommand() = %v, want an error: alpaca would connect directly", got)
	}
	if !strings.Contains(err.Error(), "upstream") {
		t.Errorf("error should name the missing upstream, got: %v", err)
	}
}

// TestBuildProxyCommandAcceptsUpstreamProxyToken is the other half: a command
// that names {{upstream_proxy}} tells alpaca the upstream without a PAC, so it
// must still be allowed.
func TestBuildProxyCommandAcceptsUpstreamProxyToken(t *testing.T) {
	t.Parallel()

	fp := &ForwarderProxyConfig{
		ProxyServer:             "proxy.example.com",
		Port:                    8080,
		Username:                "user",
		PasswordKeychainService: "svc",
	}
	cfg := alpacaCmdCfg(fp, ProxyModeForward, "alpaca", "-x", "{{upstream_proxy}}")

	got, err := buildProxyCommand(cfg, cfg.Alpaca)
	if err != nil {
		t.Fatalf("buildProxyCommand() error = %v", err)
	}
	want := []string{"alpaca", "-x", "proxy.example.com:8080"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("buildProxyCommand() = %v, want %v", got, want)
	}
}

// TestRedactPasswordFromCommand covers the shapes an operator writes by hand.
// "--password=x" and the short forms all slipped past the version that only
// looked for "--password" followed by whitespace.
func TestRedactPasswordFromCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
	}{
		{name: "long flag, space", args: []string{"alpaca", "--password", "s3cret"}},
		{name: "long flag, equals", args: []string{"alpaca", "--password=s3cret"}},
		{name: "short flag", args: []string{"alpaca", "-pass", "s3cret"}},
		{name: "token flag", args: []string{"alpaca", "--token=s3cret"}},
		{name: "basic credentials", args: []string{"BASIC_CREDENTIALS=user:s3cret", "alpaca"}},
		{name: "url userinfo", args: []string{"alpaca", "-x", "http://user:s3cret@proxy:8080"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := redactPasswordFromCommand(tt.args)
			if strings.Contains(got, "s3cret") {
				t.Errorf("redactPasswordFromCommand(%q) leaked the password: %q", tt.args, got)
			}
			if !strings.Contains(got, "********") {
				t.Errorf("redactPasswordFromCommand(%q) = %q, want a mask", tt.args, got)
			}
		})
	}
}
