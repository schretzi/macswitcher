package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// updateZshProxy rewrites ~/.zsh/rcs/proxy, the file the shell sources for
// its proxy environment and Starship reads for the prompt.
//
// filterAddr is the filtering proxy's host:port when it is in the path for
// this context, empty otherwise. It makes PROXY_STATE three-valued -
// off / on / filtered - because "on" alone cannot distinguish a proxy that
// filters from one that does not, and the whole point of the filter is that
// you can tell.
//
// What this deliberately does NOT claim: that the filter is answering right
// now. The file is written when the context is applied, so it describes
// routing, not liveness - a filter that dies an hour later still reads
// "filtered" here. `macswitcher status` probes the port and is the place
// that answers the other question.
func updateZshProxy(proxyURL, noProxy string, enable bool, filterAddr string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	rcDir := filepath.Join(home, ".zsh", "rcs")
	if err := os.MkdirAll(rcDir, 0o750); err != nil {
		return err
	}
	rcPath := filepath.Join(rcDir, "proxy")

	host := ""
	port := ""
	if strings.TrimSpace(proxyURL) != "" {
		u, err := url.Parse(proxyURL)
		if err != nil {
			return fmt.Errorf("invalid proxy url %q: %w", proxyURL, err)
		}
		host = u.Hostname()
		port = u.Port()
	}
	if noProxy == "" {
		noProxy = "localhost," + loopbackLocal + "," + loopbackIPv6
	}

	state := ProxyModeOff
	switch {
	case enable && strings.TrimSpace(filterAddr) != "":
		state = proxyStateFiltered
	case enable:
		state = proxyStateOn
	}
	if !enable {
		filterAddr = ""
	}

	content := strings.Join([]string{
		"# Proxy configuration values (managed by macswitcher)",
		fmt.Sprintf("export PROXY_STATE=%q", state),
		fmt.Sprintf("export PROXY_FILTER=%q", filterAddr),
		fmt.Sprintf("export PROXY_HOST=%q", host),
		fmt.Sprintf("export PROXY_PORT=%q", port),
		fmt.Sprintf("export PROXY_URL=%q", proxyURL),
		fmt.Sprintf("export PROXY_NO_PROXY=%q", noProxy),
		fmt.Sprintf("export http_proxy=%q", proxyURL),
		fmt.Sprintf("export https_proxy=%q", proxyURL),
		fmt.Sprintf("export HTTP_PROXY=%q", proxyURL),
		fmt.Sprintf("export HTTPS_PROXY=%q", proxyURL),
		fmt.Sprintf("export no_proxy=%q", noProxy),
		fmt.Sprintf("export NO_PROXY=%q", noProxy),
		"",
	}, "\n")

	return os.WriteFile(rcPath, []byte(content), 0o600)
}

func updateDockerProxy(proxyURL, noProxy string, enable bool) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dockerConfig := filepath.Join(home, ".docker", "config.json")
	if err := os.MkdirAll(filepath.Dir(dockerConfig), 0o750); err != nil {
		return err
	}
	obj := map[string]any{}
	if b, err := os.ReadFile(dockerConfig); err == nil { // #nosec G304 -- fixed path under the user's own home dir
		if len(strings.TrimSpace(string(b))) > 0 {
			if err := json.Unmarshal(b, &obj); err != nil {
				return fmt.Errorf("parse docker config: %w", err)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	proxiesAny, ok := obj["proxies"]
	var proxies map[string]any
	if ok {
		cast, ok := proxiesAny.(map[string]any)
		if !ok {
			return errors.New("docker config proxies field is not an object")
		}
		proxies = cast
	} else {
		proxies = map[string]any{}
		obj["proxies"] = proxies
	}

	if enable {
		proxies["default"] = map[string]any{
			"httpProxy":  proxyURL,
			"httpsProxy": proxyURL,
			"noProxy":    noProxy,
		}
	} else {
		delete(proxies, "default")
		if len(proxies) == 0 {
			delete(obj, "proxies")
		}
	}

	b, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(dockerConfig, append(b, '\n'), 0o600)
}

// proxyEnvNames are the variables published to launchd, in the order they are
// written. Both cases are set because Go's http.ProxyFromEnvironment accepts
// either, but other runtimes in this setup are not so tolerant - curl reads
// only the lowercase spelling, and some Python tooling only the uppercase.
//
// HTTP_PROXY is deliberately absent in its lowercase form's usual company:
// CGI environments treat lowercase http_proxy as attacker-controlled, but a
// launchd agent is not a CGI, so the pair is safe here.
var proxyEnvNames = []struct{ proxy, noProxy string }{
	{proxy: "HTTP_PROXY", noProxy: "NO_PROXY"},
	{proxy: "HTTPS_PROXY", noProxy: ""},
	{proxy: "http_proxy", noProxy: "no_proxy"},
	{proxy: "https_proxy", noProxy: ""},
}

// Stubbed in tests.
var runLaunchctl = func(args ...string) error { return runCommand("launchctl", args...) }

// updateLaunchdProxy publishes the proxy environment into the user's launchd
// GUI domain. This is the only way an agent started by launchd can see it:
// launchd does not source the shell's rc files, so an agent inherits an
// environment holding little more than PATH - the ~/.zsh/rcs/proxy file that
// updateZshProxy writes is invisible to it.
//
// The failure this fixes is not obviously a proxy failure. A Go program whose
// transport has no proxy resolves the target host itself and reports
// "no such host", which reads like broken DNS; with a proxy it never resolves
// the name at all and hands it to the proxy instead. tunneling's IAP dialer
// failing every tunnel with `lookup oauth2.googleapis.com: no such host`,
// while the same binary worked from a shell, is what this is for.
//
// Two limits worth knowing. launchctl setenv only reaches processes started
// *after* it runs, so a context switch has to restart the agents that care -
// that is what apps.restart is for. And Go caches the environment on the
// first ProxyFromEnvironment call, so even a live agent would not pick up a
// change without restarting. Both point the same way: list the agent in
// apps.restart rather than expecting it to notice.
//
// Non-fatal by design. Every other step here writes a file in the user's own
// home and effectively cannot fail, but launchctl needs a GUI domain to talk
// to; over SSH there is none. Aborting the switch there would leave the
// network half-configured, which is worse than an agent missing its proxy.
func updateLaunchdProxy(proxyURL, noProxy string, enable bool) error {
	if noProxy == "" {
		noProxy = "localhost," + loopbackLocal + "," + loopbackIPv6
	}
	for _, name := range proxyEnvNames {
		vars := []struct{ key, value string }{{key: name.proxy, value: proxyURL}}
		if name.noProxy != "" {
			vars = append(vars, struct{ key, value string }{key: name.noProxy, value: noProxy})
		}
		for _, v := range vars {
			var err error
			if enable {
				err = runLaunchctl("setenv", v.key, v.value)
			} else {
				err = runLaunchctl("unsetenv", v.key)
			}
			if err != nil {
				return fmt.Errorf("publish %s to launchd: %w", v.key, err)
			}
		}
	}
	return nil
}

// restartProxyConsumers restarts the agents named in local_proxy.restart_agents
// so they pick up the environment updateLaunchdProxy just published.
//
// Best effort per agent, and it keeps going after a failure: these are
// conveniences layered on top of a network change that has already succeeded,
// and one agent refusing to restart is no reason to report the switch itself
// as failed.
func restartProxyConsumers(cfg Config) {
	for _, name := range cfg.LocalProxy.RestartAgents {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		daemon, ok := cfg.Daemons[name]
		if !ok {
			fmt.Fprintf(os.Stderr, "warning: local_proxy.restart_agents names %q, which is not defined under daemons\n", name)
			continue
		}
		if err := runDaemonAction(name, daemon, actionRestart, daemonActionUnattended); err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not restart %q for the new proxy environment: %v\n", name, err)
		}
	}
}

// A context's apps: lists run in TWO phases, at opposite ends of the switch.
//
// stopContextDaemons runs apps.stop BEFORE anything else - before the DHCP
// reset, before preflight, before the network location changes. The case that
// forces it: switching into the office context while the VPN is still up.
// The tunnel owns the default route and its own resolvers, so the DHCP reset
// gets no lease and preflight resolves nothing, and the switch dies at step
// one having only confirmed that the machine is still on the old network.
// Stopping first is not a tidier order, it is the difference between the
// switch working and not.
//
// startContextDaemons runs restart, reload and start AFTER the network
// location has been selected - a tunnel has to dial out over the network the
// machine is now on, and an agent restarted before the move would come back
// holding the old network's idea of everything.
func stopContextDaemons(cfg Config, ctx SwitchContext) error {
	for _, name := range ctx.Apps.Stop {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		daemon, ok := cfg.Daemons[name]
		if !ok {
			return fmt.Errorf("contexts apps.stop names %q, which is not defined under daemons", name)
		}
		if err := runDaemonAction(name, daemon, actionStop, daemonActionUnattended); err != nil {
			return fmt.Errorf("stopping %q: %w", name, err)
		}
		// Waiting matters for the same reason the stop is early at all:
		// launchctl returns once the unload is requested, not once the tunnel
		// is gone, and a utun still holding the default route defeats the
		// whole point of having stopped it.
		if daemon.isTunnel() {
			waitForTunnelDown(name, daemon)
		}
	}
	return nil
}

func startContextDaemons(cfg Config, ctx SwitchContext) error {
	phases := []struct {
		verb    string
		daemons []string
	}{
		{verb: actionRestart, daemons: ctx.Apps.Restart},
		{verb: actionReload, daemons: ctx.Apps.Reload},
		{verb: actionStart, daemons: ctx.Apps.Start},
	}
	for _, phase := range phases {
		for _, name := range phase.daemons {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			daemon, ok := cfg.Daemons[name]
			if !ok {
				return fmt.Errorf("contexts apps.%s names %q, which is not defined under daemons", phase.verb, name)
			}
			if err := runDaemonAction(name, daemon, phase.verb, daemonActionUnattended); err != nil {
				return fmt.Errorf("%s %q: %w", phase.verb, name, err)
			}
			if daemon.isTunnel() {
				waitForTunnel(name, daemon)
			}
		}
	}
	return nil
}

// How long a tunnel is given to come up or go down, and how often it is
// checked. Vars so a test can shrink them.
var (
	vpnUpTimeout      = 60 * time.Second
	vpnUpPollInterval = time.Second
	// Coming down is quick - the interface disappears as soon as the process
	// releases it - so the budget is a fraction of the one for coming up.
	tunnelDownTimeout = 15 * time.Second
)

// waitForTunnel blocks until the tunnel's interface has an address, which is
// the only signal that it actually negotiated - starting the agent merely
// means launchd accepted the job.
//
// The wait is what keeps the rest of the switch off a half-open tunnel. The
// step after this points unbound at the context's upstreams, and for a tunnel
// context those resolvers live inside the tunnel; racing the client to them
// takes DNS down while it is still resolving its own gateway through the old
// network.
//
// Keyed on the entry's interface: rather than on the name "vpn", which is what
// it used to be. A second tunnel under any other name got none of this, and
// the name said nothing a reader could verify - whereas `interface: utun99` is
// checkable and is the thing actually being waited on.
//
// Not fatal on timeout. A tunnel that is slow but coming is common enough that
// aborting here would be worse than continuing, and checkDNSResolution further
// down is the check that actually decides whether the switch worked.
func waitForTunnel(name string, daemon DaemonConfig) {
	iface := strings.TrimSpace(daemon.Interface)
	if iface == "" {
		return
	}
	if up, _ := vpnInterfaceStatus(iface); up {
		return
	}
	logf("waiting for the %s tunnel on %s (up to %s)...\n", name, iface, vpnUpTimeout)
	deadline := time.Now().Add(vpnUpTimeout)
	for {
		if up, detail := vpnInterfaceStatus(iface); up {
			logf("%s\n", detail)
			return
		}
		if !time.Now().Before(deadline) {
			logf("warning: the %s tunnel on %s did not come up within %s; continuing anyway\n", name, iface, vpnUpTimeout)
			return
		}
		time.Sleep(vpnUpPollInterval)
	}
}

// waitForTunnelDown blocks until the tunnel's interface no longer carries an
// address.
//
// The mirror of waitForTunnel, and needed for the same kind of reason: a stop
// returns once launchd has been asked, not once the interface is gone, and the
// step right after a stop is usually the DHCP reset. A utun that still holds
// the default route while that runs is exactly the failure stopping it early
// was meant to prevent.
//
// Also not fatal: if it is still up after the timeout, the switch goes on and
// the DHCP reset either works or does not, which is more informative than
// refusing to try.
func waitForTunnelDown(name string, daemon DaemonConfig) {
	iface := strings.TrimSpace(daemon.Interface)
	if iface == "" {
		return
	}
	if up, _ := vpnInterfaceStatus(iface); !up {
		return
	}
	logf("waiting for the %s tunnel on %s to go down (up to %s)...\n", name, iface, tunnelDownTimeout)
	deadline := time.Now().Add(tunnelDownTimeout)
	for {
		if up, _ := vpnInterfaceStatus(iface); !up {
			logf("%s is down\n", iface)
			return
		}
		if !time.Now().Before(deadline) {
			logf("warning: %s still has an address after %s; continuing anyway\n", iface, tunnelDownTimeout)
			return
		}
		time.Sleep(vpnUpPollInterval)
	}
}
