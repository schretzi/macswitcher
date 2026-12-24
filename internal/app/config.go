package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

type Config struct {
	CurrentContext  string            `yaml:"-" mapstructure:"-"`
	LocalProxy      LocalProxyConfig  `yaml:"local_proxy" mapstructure:"local_proxy"`
	Alpaca          AlpacaConfig      `yaml:"alpaca" mapstructure:"alpaca"`
	NetworkServices []string          `yaml:"network_services" mapstructure:"network_services"`
	DNS             DNSConfig         `yaml:"dns" mapstructure:"dns"`
	Unbound         UnboundConfig     `yaml:"unbound" mapstructure:"unbound"`
	FilterProxy     FilterProxyConfig `yaml:"filter_proxy" mapstructure:"filter_proxy"`
	// Daemons is the single registry of things macswitcher can show, act on,
	// and let a context act on. It absorbed the former `applications:` block;
	// see DaemonConfig for why the two were one thing all along.
	Daemons  map[string]DaemonConfig  `yaml:"daemons" mapstructure:"daemons"`
	Contexts map[string]SwitchContext `yaml:"-" mapstructure:"-"`
}

type LocalProxyConfig struct {
	Host    string   `yaml:"host" mapstructure:"host"`
	Port    int      `yaml:"port" mapstructure:"port"`
	NoProxy []string `yaml:"no_proxy" mapstructure:"no_proxy"`
	// RestartAgents names entries in `daemons` that read their proxy
	// from the launchd environment and therefore cannot notice a change on
	// their own. They are restarted after the proxy is applied, which is the
	// only point at which the new environment exists.
	//
	// This is deliberately not a per-context apps.restart list. Those run
	// early in a switch - before DNS and long before the proxy - so an agent
	// restarted there would inherit the environment of the context being left.
	// It also does not vary by context: an agent that consumes the proxy needs
	// the restart in every context, including the one that turns the proxy off.
	//
	// Restarting is required rather than merely convenient: Go caches the
	// environment on its first http.ProxyFromEnvironment call, so even a
	// running process that could see the new value would not use it.
	RestartAgents []string `yaml:"restart_agents,omitempty" mapstructure:"restart_agents"`
}

// FilterProxyConfig is the local URL-filtering proxy alpaca forwards to in
// direct contexts - privoxy on this machine. See internal/app/filterproxy.go
// for why enabling it means generating a PAC file.
type FilterProxyConfig struct {
	Enabled bool   `yaml:"enabled" mapstructure:"enabled"`
	Host    string `yaml:"host" mapstructure:"host"`
	Port    int    `yaml:"port" mapstructure:"port"`
	// FailOpen adds a DIRECT fallback to the generated PAC, so a filter that
	// is not listening costs filtering rather than connectivity. The honest
	// trade either way: fail-open browses unfiltered without saying so (which
	// is what `macswitcher status` is for), fail-closed takes the network
	// down with the filter.
	FailOpen bool `yaml:"fail_open" mapstructure:"fail_open"`
	// Direct names hosts and domains that bypass the filter, on top of
	// local_proxy.no_proxy. A leading dot matches subdomains.
	Direct []string `yaml:"direct,omitempty" mapstructure:"direct"`
	// PACFile overrides where the generated PAC is written. Empty means
	// ~/.local/state/macswitcher/filter.pac - it is generated state, not
	// something to edit.
	PACFile string `yaml:"pac_file,omitempty" mapstructure:"pac_file"`
}

type SwitchContext struct {
	MacOSNetworkLocation string           `yaml:"mac_network_location" mapstructure:"mac_network_location"`
	DNS                  ContextDNSConfig `yaml:"dns" mapstructure:"dns"`
	Upstreams            []string         `yaml:"upstreams" mapstructure:"upstreams"`
	// Rejected on load rather than ignored. This was unbound_forwarders, and
	// the same list now drives unbound's forwarders file - a context still
	// carrying the old key would switch networks without changing a single
	// upstream, and nothing would say so.
	UnboundForwardersRemoved []string `yaml:"unbound_forwarders,omitempty" mapstructure:"unbound_forwarders"`
	ProxyMode                string   `yaml:"proxy_mode" mapstructure:"proxy_mode"`
	// PreflightHosts adds names that must resolve BEFORE a switch into this
	// context begins - on top of the ones macswitcher can derive itself
	// (dns.check_host, and the forward proxy's own hostname).
	//
	// The name to put here is usually the VPN gateway. macswitcher does not
	// derive that one, and deliberately so: it lives in an employer-specific
	// file that an employer-specific script reads, and teaching a general
	// tool to go looking there would bake one organisation's layout into it.
	// As data in a context, it costs one line.
	//
	// Why it matters: applyContext starts the VPN before it repoints the
	// resolvers, because the tunnel has to resolve its own gateway through
	// the network the machine is still on. If the currently configured
	// resolvers are broken, that lookup fails, the switch is rolled back to
	// the previous context - which is equally broken - and no further switch
	// can succeed. Naming the gateway here turns that dead end into a
	// diagnosis before anything is touched.
	// Network is the IPv4 configuration to apply per network service, keyed by
	// the service name `networksetup -listallnetworkservices` prints.
	//
	// A service NOT named here is left exactly as it is. Not set to DHCP:
	// "unmentioned" has to mean "none of my business", or a context that
	// configures the Wi-Fi would silently take the dock's configuration away
	// with it.
	//
	// Keys are matched case-insensitively against the services the machine
	// actually has, for two reasons. Viper lower-cases every map key it loads,
	// so "Wi-Fi" arrives here as "wi-fi" whatever the file says - and nobody
	// should have to get the capitalisation of "Targus USB-C DV4K Docking
	// Stati" right by hand.
	Network        map[string]NetworkServiceConfig `yaml:"network,omitempty" mapstructure:"network"`
	PreflightHosts []string                        `yaml:"preflight_hosts,omitempty" mapstructure:"preflight_hosts"`
	ForwarderProxy *ForwarderProxyConfig           `yaml:"forwarder_proxy,omitempty" mapstructure:"forwarder_proxy"`
	Alpaca         *AlpacaConfig                   `yaml:"alpaca,omitempty" mapstructure:"alpaca"`
	Apps           LifecycleConfig                 `yaml:"apps" mapstructure:"apps"`
}

// NetworkServiceConfig is one network service's IPv4 configuration.
//
// IPv6 is deliberately absent: `-setv6manual` is its own topic, and a
// misconfigured IPv6 is considerably harder to diagnose than a misconfigured
// IPv4. Add it when there is a case that needs it.
type NetworkServiceConfig struct {
	// IPv4 is "dhcp" or "manual". Empty means dhcp, since that is what a
	// service is unless someone decided otherwise.
	IPv4 string `yaml:"ipv4,omitempty" mapstructure:"ipv4"`
	// Address, Netmask and Router are required when IPv4 is "manual" and
	// rejected otherwise - a static address left behind on a service switched
	// back to DHCP is a trap for whoever reads the file next.
	//
	// Netmask accepts both spellings: 255.255.255.0 and a /24 prefix.
	Address string `yaml:"address,omitempty" mapstructure:"address"`
	Netmask string `yaml:"netmask,omitempty" mapstructure:"netmask"`
	Router  string `yaml:"router,omitempty" mapstructure:"router"`
}

// IPv4 modes, as the `ipv4:` field accepts them.
const (
	ipv4ModeDHCP   = "dhcp"
	ipv4ModeManual = "manual"
)

// validIPv4Modes is what the TUI offers and config validate accepts.
var validIPv4Modes = []string{ipv4ModeDHCP, ipv4ModeManual}

// normalizeIPv4Mode maps a value (case-insensitive, empty meaning the default)
// to one of the two constants.
func normalizeIPv4Mode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), ipv4ModeManual) {
		return ipv4ModeManual
	}
	return ipv4ModeDHCP
}

type DNSConfig struct {
	LocalResolver string `yaml:"local_resolver" mapstructure:"local_resolver"`
}

type ContextDNSConfig struct {
	NetworkServices []string `yaml:"network_services" mapstructure:"network_services"`
	Resolvers       []string `yaml:"resolvers" mapstructure:"resolvers"`
	// CheckHost overrides the name a switch resolves to decide whether DNS
	// works. The defaults - google.com, or the forward proxy's own hostname -
	// both assume the network resolves public names, and a corporate network
	// reached over a VPN does not have to: its resolvers may serve the
	// intranet only, which makes google.com a test of the wrong thing and
	// fails a switch that in fact worked. Point this at an intranet name that
	// is always resolvable on the network the context describes.
	CheckHost string `yaml:"check_host,omitempty" mapstructure:"check_host"`
	// SearchDomains is the DNS search list to apply, completing single-label
	// names. Needed when a corporate PAC nominates its proxy by short name
	// ("PROXY proxy:8080"), which nothing else can resolve. Left empty the
	// search list is cleared, so a suffix set for one context cannot leak
	// into the next.
	SearchDomains []string `yaml:"search_domains,omitempty" mapstructure:"search_domains"`
	// UpstreamSource says where THIS switch's upstream forwarders come from:
	//
	//   - "" or "fixed" (the default): the Upstreams list above.
	//   - "dhcp": whatever DNS servers DHCP offers on this network, read back
	//     from the live lease and used instead of Upstreams. In memory only -
	//     the context file is never rewritten - so a renumbered corporate
	//     resolver is picked up on the next switch rather than needing an edit.
	//
	// Split out of ResetToDHCP, which used to imply both. That conflated two
	// unrelated wishes, and the cost was silent: of five contexts that set
	// reset_to_dhcp AND declared upstreams, four had their declared upstreams
	// thrown away and replaced by the local router. A VPN context is the clear
	// case - it wants the reset, because a stale resolver stops the tunnel
	// resolving its own gateway, but its upstreams live behind the tunnel and
	// DHCP on the network it is leaving knows nothing about them.
	UpstreamSource string `yaml:"upstream_source,omitempty" mapstructure:"upstream_source"`
	// ResetToDHCP hands DNS back to DHCP, before anything else, every time a
	// switch lands in THIS context.
	//
	// It is a property of the context, not of the `switch` command, quite
	// deliberately: it fixes a failure that is a property of arriving on a
	// particular network - a resolver address left over from the PREVIOUS
	// context (typically a local resolver's loopback alias, which only means
	// anything on the network that context describes) surviving the move and
	// breaking DNS before this context ever gets a chance to apply its own.
	// A context that network describes, like "office", wants this on every
	// switch into it, including a switch started from the TUI's switch
	// modal - which simply runs `macswitcher switch <context>` and therefore
	// picks this up for free, with no flag to remember.
	//
	// It no longer decides where the upstreams come from; see UpstreamSource.
	ResetToDHCP bool `yaml:"reset_to_dhcp,omitempty" mapstructure:"reset_to_dhcp"`
}

type AlpacaConfig struct {
	Enabled bool     `yaml:"enabled" mapstructure:"enabled"`
	Command []string `yaml:"command" mapstructure:"command"`
}

type LifecycleConfig struct {
	Restart []string `yaml:"restart" mapstructure:"restart"`
	Stop    []string `yaml:"stop" mapstructure:"stop"`
	Start   []string `yaml:"start" mapstructure:"start"`
	Reload  []string `yaml:"reload" mapstructure:"reload"`
}

// UnboundConfig points at unbound's forwarders file, which a context's
// Upstreams are written into on every switch. Leave ForwardersFile empty and
// macswitcher never touches it.
type UnboundConfig struct {
	ForwardersFile string `yaml:"forwarders_file" mapstructure:"forwarders_file"`
}

// DaemonConfig is one thing macswitcher can show the state of, act on, and
// let a context act on: a launchd job, or a plain program that is not one.
//
// It replaces what used to be two blocks. `daemons:` described launchd jobs
// that the TUI could show, `applications:` described command lists that a
// switch could run, and five entries in a real config had to appear in BOTH
// to get both - which is how `applications.vpn` ended up a hand-written
// `launchctl bootstrap` against a label `daemons.vpn` already knew, with the
// label spelled out three more times inside shell strings. The split was never
// between kinds of thing; it was between two things macswitcher wanted to do
// with the same thing.
//
// The one real distinction is whether launchd knows the entry:
//
//   - With Label, macswitcher drives it through launchctl itself and needs no
//     commands at all. State comes from `launchctl print`, so the TUI can
//     report running/loaded/pid/runs, and enable/disable work.
//   - Without Label, the entry is a program launchd has never heard of -
//     Docker Desktop is started with `open -a` and quit with AppleScript - so
//     Start/Stop/Restart/Reload are the only way to act on it, and there is no
//     launchd state to show. the TUI still lists it and still runs
//     StatusCommand.
//
// Daemons is keyed by an arbitrary name, so a new entry needs no Go change. A
// handful of names (knownDaemonKeys in daemons.go) additionally get a built-in
// status line; anything else falls back to launchd state plus StatusCommand.
type DaemonConfig struct {
	// Label is the launchd label. Set it and macswitcher handles every action
	// through launchctl; leave it out and the action commands below become
	// mandatory. Its plist is expected to exist already at the standard
	// per-scope path - macswitcher installs no one else's job.
	Label string `yaml:"label,omitempty" mapstructure:"label"`
	// Scope is "user" (default): a per-user LaunchAgent loaded in the gui/<uid>
	// domain from ~/Library/LaunchAgents/<label>.plist. Set to "system" for a
	// LaunchDaemon loaded in the system domain from
	// /Library/LaunchDaemons/<label>.plist.
	//
	// A system-scoped action runs under sudo. In the TUI that sudo may
	// prompt on the real terminal; in a context switch it is `sudo -n`, which
	// fails rather than hanging a non-interactive switch on a password nobody
	// is watching. Either way macswitcher execs launchctl DIRECTLY rather than
	// through `sh -c`, so a sudoers rule naming the real launchctl invocation
	// actually matches - wrapping it in a shell made sudo see /bin/sh, which
	// is why half the entries in a real config used to carry their own
	// `sudo -n /bin/launchctl ...` override just to be matchable.
	Scope string `yaml:"scope,omitempty" mapstructure:"scope"`
	// Interface is the network interface this entry brings up, e.g. "utun99"
	// for a VPN. Setting it makes this a TUNNEL, which changes a switch in two
	// ways: a context that starts it waits for the interface to carry an
	// address before going on, and the resolver rewrite is held back until the
	// tunnel exists, because the tunnel has to resolve its own gateway through
	// the network the machine is still on.
	//
	// This is what replaced the hard-coded name "vpn". launchd accepting a
	// supervisor process does not prove a tunnel negotiated, and a second
	// tunnel under any other name used to get none of this.
	Interface string `yaml:"interface,omitempty" mapstructure:"interface"`
	// Control selects which of launchd's two levels an action acts on, and is
	// only meaningful with a Label:
	//
	//   - "job" (default): bootstrap/bootout. Loads and unloads the job
	//     definition. Right for the usual RunAtLoad job, where loading it is
	//     starting it.
	//   - "process": kickstart/kill. Acts on the process of a job that stays
	//     loaded. Required for a RunAtLoad=false job, where bootstrap only
	//     registers it and never runs anything - starting such a job with
	//     bootstrap looks like it worked and leaves the server down.
	//
	// Restart is `kickstart -k` under both, falling back to a start when the
	// job is not loaded at all.
	Control string `yaml:"control,omitempty" mapstructure:"control"`
	// StatusCommand, if set, is run unprivileged (whatever Scope says) on
	// every refresh, and its stdout is shown as this entry's detail in
	// the TUI - "ollama ps" to report whether the server is actually
	// listening, "kanata --list" for the keyboards a remapper sees.
	//
	// A shell string, not an argv list, and the one field that stays one: the
	// useful ones end in `|| echo stopped` or pipe through awk, because a
	// daemon being down is an ordinary state and must not surface as a bare
	// "status_command failed".
	StatusCommand string `yaml:"status_command,omitempty" mapstructure:"status_command"`
	// RunningCommand decides whether a LABEL-LESS entry counts as running: it
	// is run on every refresh and exit 0 means yes.
	//
	// Without it such an entry has no state at all, because launchd has none
	// to give - which left Docker Desktop and Stream Deck showing nothing but
	// "no launchd job" in a list whose entire purpose is reporting what is up.
	// A GUI application does have an observable state, it just is not launchd
	// that knows it: `pgrep -x Docker`, `docker ps -q`, `osascript -e
	// 'application "X" is running'`.
	//
	// Kept separate from StatusCommand rather than reusing its exit code,
	// because the useful status commands deliberately end in `|| echo stopped`
	// so that "stopped" reads as detail rather than as a failure - they always
	// exit 0 and could never answer this. A shell string, like StatusCommand,
	// since the probes that work are pipelines.
	//
	// Ignored when Label is set: launchd's own answer is authoritative there,
	// and cheaper.
	RunningCommand string `yaml:"running_command,omitempty" mapstructure:"running_command"`
	// Start, Stop, Restart and Reload are argv lists, run without a shell.
	// They are mandatory for an entry with no Label and an override for one
	// that has it.
	//
	// Argv rather than a shell string, for the same reason Scope's comment
	// gives: a command matched by sudoers has to be the command sudo sees. A
	// shell is still available by asking for one - `[sh, -c, "a && b"]` -
	// which makes the cost visible at the point it is paid.
	//
	// launchd has no reload, so Reload on a labelled entry is `kill -HUP`.
	Start   []string `yaml:"start,omitempty" mapstructure:"start"`
	Stop    []string `yaml:"stop,omitempty" mapstructure:"stop"`
	Restart []string `yaml:"restart,omitempty" mapstructure:"restart"`
	Reload  []string `yaml:"reload,omitempty" mapstructure:"reload"`
}

// Control values. They name launchd's own two levels rather than inventing
// words for them.
const (
	// controlJob is bootstrap/bootout: the job definition.
	controlJob = "job"
	// controlProcess is kickstart/kill: the process of a job that stays
	// loaded, which is the only thing that starts a RunAtLoad=false job.
	controlProcess = "process"
)

// normalizeControl maps a Control value (case-insensitive, empty meaning the
// default) to controlJob or controlProcess.
func normalizeControl(control string) string {
	if strings.EqualFold(strings.TrimSpace(control), controlProcess) {
		return controlProcess
	}
	return controlJob
}

// command returns the configured argv for verb, or nil.
func (d DaemonConfig) command(verb string) []string {
	switch verb {
	case actionStart:
		return d.Start
	case actionStop:
		return d.Stop
	case actionRestart:
		return d.Restart
	case actionReload:
		return d.Reload
	default:
		return nil
	}
}

// configured reports whether this entry describes anything macswitcher can
// act on or report. An entry with neither a label nor a single command is a
// placeholder - a name someone wrote down and never filled in - and the TUI
// hides it rather than showing a row that can do nothing.
func (d DaemonConfig) configured() bool {
	if strings.TrimSpace(d.Label) != "" {
		return true
	}
	if strings.TrimSpace(d.StatusCommand) != "" || strings.TrimSpace(d.RunningCommand) != "" {
		return true
	}
	for _, verb := range []string{actionStart, actionStop, actionRestart, actionReload} {
		if len(d.command(verb)) > 0 {
			return true
		}
	}
	return false
}

// isTunnel reports whether this entry brings up a network interface, which is
// what a switch keys its tunnel handling on. See Interface.
func (d DaemonConfig) isTunnel() bool {
	return strings.TrimSpace(d.Interface) != ""
}

type ForwarderProxyConfig struct {
	ProxyServer             string   `yaml:"proxy_server" mapstructure:"proxy_server"`
	Port                    int      `yaml:"port" mapstructure:"port"`
	Username                string   `yaml:"username,omitempty" mapstructure:"username"`
	PasswordKeychainService string   `yaml:"password_keychain_service,omitempty" mapstructure:"password_keychain_service"`
	PasswordKeychainAccount string   `yaml:"password_keychain_account,omitempty" mapstructure:"password_keychain_account"`
	PacFile                 string   `yaml:"pac_file" mapstructure:"pac_file"`
	AuthAllowlist           []string `yaml:"auth_allowlist" mapstructure:"auth_allowlist"`
}

// Action names, as they appear in a context's `apps:` lists and in the
// `applications:` command map.
const (
	actionStart   = "start"
	actionStop    = "stop"
	actionRestart = "restart"
	actionReload  = "reload"
	// actionEnable and actionDisable are TUI-only: unlike the four
	// above they are not service commands a context can configure, they map
	// to launchctl enable/disable - a persisted override that outlives a
	// reboot, which is why disable counts as destructive.
	actionEnable  = "enable"
	actionDisable = "disable"
)

// Names of the managed applications macswitcher knows about by name, as used
// as keys in the `applications:` map.
const (
	appAlpaca = "alpaca"
	// appUnbound is unbound, this machine's local DNS resolver. A context
	// switch rewrites its forwarders file and restarts it.
	appUnbound = "unbound"
	// appVPN identifies the configurable application whose start/restart
	// action is followed by a tunnel-readiness wait.
	appVPN = "vpn"
)

// defaultFilterProxyPort is privoxy's own default listen port.
const defaultFilterProxyPort = 8118

// Loopback addresses. mDNSResponder owns 127.0.0.1:53, so the local resolver
// listens on another loopback alias - unbound uses 127.0.0.2. The aliases are
// created at boot by com.schretzi.localhost-alias (MacbookSetup's
// localhost_alias role); see MacbookSetup/Setup.md -> DNS.
//
// This is only the default written into a fresh config. A machine pointing
// somewhere else sets dns.local_resolver.
const (
	loopbackLocal    = "127.0.0.1"
	loopbackResolver = "127.0.0.2"
	// loopbackIPv6 appears in every no_proxy list and in the generated PAC's
	// direct rules.
	loopbackIPv6 = "::1"
	// hostKubernetes is the /etc/hosts alias for the cluster API server, in
	// the default no_proxy list because it resolves only on this machine.
	hostKubernetes = "kubernetes"
	// PROXY_STATE values in ~/.zsh/rcs/proxy. "off" is spelled by
	// ProxyModeOff, which happens to be the same word.
	proxyStateOn       = "on"
	proxyStateFiltered = "filtered"
)

// contextHome is the context `config init` seeds and falls back to.
const contextHome = "home"

// Placeholders substituted into a context's alpaca command line.
const (
	placeholderLocalHost = "{{local_host}}"
	placeholderLocalPort = "{{local_port}}"
	placeholderPACFile   = "{{pac_file}}"
)

const (
	defaultConfigRelPath = ".config/macswitcher/config.yaml"
	runtimeStateFile     = "state.json"

	// ProxyModeOff removes all proxy configuration (shell, system settings, Docker, ...).
	ProxyModeOff = "off"
	// ProxyModeDirect points system settings at the local proxy, which then reaches the
	// internet directly without an upstream forwarder.
	ProxyModeDirect = "direct"
	// ProxyModeForward points system settings at the local proxy, which then forwards
	// requests to the upstream proxy defined in forwarder_proxy.
	ProxyModeForward = "forward"
)

// Upstream sources, as dns.upstream_source accepts them.
const (
	// upstreamSourceFixed uses the context's own Upstreams list.
	upstreamSourceFixed = "fixed"
	// upstreamSourceDHCP reads the live DHCP lease instead.
	upstreamSourceDHCP = "dhcp"
)

// validUpstreamSources is what the TUI offers and config validate accepts.
var validUpstreamSources = []string{upstreamSourceFixed, upstreamSourceDHCP}

// normalizeUpstreamSource maps a value (case-insensitive, empty meaning the
// default) to one of the two constants.
//
// Fixed is the default quite deliberately: a context that bothered to declare
// `upstreams:` meant them, and the old behaviour of discarding them whenever
// reset_to_dhcp happened to be set was the bug this field exists to fix.
func normalizeUpstreamSource(source string) string {
	if strings.EqualFold(strings.TrimSpace(source), upstreamSourceDHCP) {
		return upstreamSourceDHCP
	}
	return upstreamSourceFixed
}

// isValidUpstreamSource reports whether source (case-insensitive, empty
// allowed) is one of the accepted values.
func isValidUpstreamSource(source string) bool {
	if strings.TrimSpace(source) == "" {
		return true
	}
	for _, valid := range validUpstreamSources {
		if strings.EqualFold(source, valid) {
			return true
		}
	}
	return false
}

// validProxyModes lists the only accepted values for a context's proxy_mode.
var validProxyModes = []string{ProxyModeOff, ProxyModeDirect, ProxyModeForward}

// isValidProxyMode reports whether mode (case-insensitive) is one of off, direct, or forward.
func isValidProxyMode(mode string) bool {
	for _, valid := range validProxyModes {
		if strings.EqualFold(mode, valid) {
			return true
		}
	}
	return false
}

// isForwardProxyMode reports whether mode (case-insensitive) is "forward".
func isForwardProxyMode(mode string) bool {
	return strings.EqualFold(mode, ProxyModeForward)
}

func configPath() (string, error) {
	if custom := strings.TrimSpace(os.Getenv("MACSWITCHER_CONFIG")); custom != "" {
		return custom, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	newPath := filepath.Join(home, defaultConfigRelPath)
	return newPath, nil
}

func contextsPath(globalPath string) string {
	return filepath.Join(filepath.Dir(globalPath), "contexts")
}

func statePath(globalPath string) string {
	return filepath.Join(filepath.Dir(globalPath), runtimeStateFile)
}

func initConfig(path string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("config already exists at %s", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	cfg := Config{
		CurrentContext: contextHome,
		LocalProxy: LocalProxyConfig{
			Host:    loopbackLocal,
			Port:    3128,
			NoProxy: []string{"localhost", loopbackLocal, loopbackIPv6, hostKubernetes},
		},
		Alpaca: AlpacaConfig{
			Enabled: true,
			Command: []string{appAlpaca, "-l", placeholderLocalHost, "-p", placeholderLocalPort, "-C", placeholderPACFile},
		},
		// Off by default: it needs a filtering proxy actually listening on
		// the port, and a machine without one would otherwise generate a PAC
		// pointing at nothing.
		FilterProxy: FilterProxyConfig{
			Enabled:  false,
			Host:     loopbackLocal,
			Port:     defaultFilterProxyPort,
			FailOpen: true,
		},
		Contexts: map[string]SwitchContext{
			contextHome: {
				MacOSNetworkLocation: currentNetworkLocation(),
				DNS:                  ContextDNSConfig{NetworkServices: currentNetworkServices(), Resolvers: []string{loopbackResolver}},
				ProxyMode:            "direct",
				Apps: LifecycleConfig{
					Restart: []string{"docker"},
				},
			},
			"work": {},
		},
		NetworkServices: nil,
		DNS: DNSConfig{
			LocalResolver: loopbackResolver,
		},
		// Left unset (empty ForwardersFile) so a fresh config never writes to
		// unbound until the operator points it at a real forwarders file -
		// opt in by setting unbound.forwarders_file.
		Unbound: UnboundConfig{
			ForwardersFile: "/opt/homebrew/etc/unbound/conf.d/forwarders.conf",
		},
		// Both seeded without a Label on purpose: they are the archetypal
		// label-less entries. Docker Desktop and Stream Deck are GUI
		// applications, not launchd jobs - there is no label to print and
		// nothing for launchctl to bootstrap, so their commands are the only
		// way to act on them. They still appear in the TUI and are still
		// nameable from a context's apps: lists.
		Daemons: map[string]DaemonConfig{
			"docker": {
				Start:   []string{"open", "-a", "Docker"},
				Stop:    []string{"osascript", "-e", `tell application "Docker" to quit`},
				Restart: []string{"sh", "-c", `osascript -e 'tell application "Docker" to quit' && open -a Docker`},
			},
			"streamdeck": {
				Start: []string{"open", "-a", "Elgato Stream Deck"},
				Stop:  []string{"osascript", "-e", `tell application "Elgato Stream Deck" to quit`},
			},
		},
	}
	homeContext := cfg.Contexts[contextHome]
	homeContext.Upstreams = currentUnboundForwarders(cfg.Unbound.ForwardersFile)
	cfg.Contexts[contextHome] = homeContext
	if err := saveConfig(path, cfg); err != nil {
		return err
	}
	return saveRuntimeState(path, ConfigState{CurrentContext: contextHome})
}

type ConfigState struct {
	CurrentContext string `json:"current_context"`
}

func loadRuntimeState(path string) (ConfigState, error) {
	var state ConfigState
	b, err := os.ReadFile(statePath(path))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return state, nil
		}
		return state, err
	}
	if err := json.Unmarshal(b, &state); err != nil {
		return state, fmt.Errorf("decode runtime state: %w", err)
	}
	return state, nil
}

func saveRuntimeState(path string, state ConfigState) error {
	b, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(statePath(path), append(b, '\n'), 0o600)
}

func currentNetworkLocation() string {
	out, err := runCommandOutput("scselect")
	if err != nil {
		return "Automatic"
	}
	for line := range strings.SplitSeq(out, "\n") {
		if strings.Contains(line, "*") {
			return strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "*")), "\"")
		}
	}
	return "Automatic"
}

func currentNetworkServices() []string {
	services, err := listNetworkServices()
	if err != nil {
		return nil
	}

	return services
}

func loadConfig(path string) (Config, error) { //nolint:gocyclo // TODO: split this up. Left as-is for now because it drives live network/VPN/proxy switching and a refactor needs its own test pass.
	cfg, err := readConfigFile(path)
	if err != nil {
		return cfg, err
	}
	state, err := loadRuntimeState(path)
	if err != nil {
		return cfg, err
	}
	if state.CurrentContext != "" {
		cfg.CurrentContext = state.CurrentContext
	}
	cfg.Contexts = make(map[string]SwitchContext)
	entries, err := os.ReadDir(contextsPath(path))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return cfg, fmt.Errorf("read contexts: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".yaml" {
			continue
		}
		contextName := strings.TrimSuffix(entry.Name(), ".yaml")
		context, err := readContextFile(filepath.Join(contextsPath(path), entry.Name()))
		if err != nil {
			return cfg, fmt.Errorf("decode context %q: %w", contextName, err)
		}
		cfg.Contexts[contextName] = context
	}
	if len(cfg.Contexts) == 0 {
		return cfg, errors.New("no context files found")
	}
	// Loudly, not silently. unbound_forwarders was renamed to upstreams,
	// which now feeds unbound's forwarders file, so a context left on the
	// old key would switch networks without changing a single upstream -
	// working, quiet, and forwarding to the previous network's resolvers.
	for name, context := range cfg.Contexts {
		if len(context.UnboundForwardersRemoved) > 0 {
			return cfg, fmt.Errorf(
				"contexts.%s still uses unbound_forwarders; rename the key to upstreams", name,
			)
		}
	}
	if cfg.DNS.LocalResolver == "" {
		cfg.DNS.LocalResolver = loopbackResolver
	}
	if cfg.LocalProxy.Host == "" || cfg.LocalProxy.Port <= 0 {
		return cfg, errors.New("invalid local_proxy values")
	}
	if len(cfg.Contexts) == 0 {
		return cfg, errors.New("contexts cannot be empty")
	}
	if cfg.CurrentContext == "" {
		for k := range cfg.Contexts {
			cfg.CurrentContext = k
			break
		}
	}
	if _, ok := cfg.Contexts[cfg.CurrentContext]; !ok {
		return cfg, fmt.Errorf("current_context %q does not exist in contexts", cfg.CurrentContext)
	}
	return cfg, nil
}

func readConfigFile(path string) (Config, error) {
	var cfg Config
	settings := viper.New()
	settings.SetConfigFile(path)
	settings.SetEnvPrefix("MACSWITCHER")
	settings.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	settings.AutomaticEnv()
	if err := settings.ReadInConfig(); err != nil {
		return cfg, err
	}
	if err := settings.Unmarshal(&cfg); err != nil {
		return cfg, fmt.Errorf("decode config: %w", err)
	}
	return cfg, nil
}

func readContextFile(path string) (SwitchContext, error) {
	var context SwitchContext
	settings := viper.New()
	settings.SetConfigFile(path)
	if err := settings.ReadInConfig(); err != nil {
		return context, err
	}
	if err := settings.Unmarshal(&context); err != nil {
		return context, err
	}
	return context, nil
}

// saveGlobalConfig writes config.yaml and nothing else.
//
// Separate from saveConfig, which also rewrites every context file, because
// the TUI's daemon editor has no business touching contexts. On a real machine
// those files are symlinks into other repositories - the context definitions
// are version-controlled elsewhere and heavily commented - and rewriting all
// eleven of them to change one daemon's label would normalise and strip every
// one. The blast radius of a save should be the thing that was edited.
func saveGlobalConfig(path string, cfg Config) error {
	b, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// saveContextFile writes one context file and nothing else, for the same
// reason as saveGlobalConfig.
//
// Writes THROUGH a symlink rather than replacing it: os.WriteFile opens the
// path, so a context linked in from another repository is updated in place and
// stays linked. Replacing the link would quietly detach the context from the
// repository that owns it, and the next pull would bring the old version back.
func saveContextFile(path, name string, context SwitchContext) error {
	b, err := yaml.Marshal(context)
	if err != nil {
		return fmt.Errorf("encode context %q: %w", name, err)
	}
	dir := contextsPath(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	contextPath := filepath.Join(dir, name+".yaml")
	if err := os.WriteFile(contextPath, append(b, '\n'), 0o600); err != nil {
		return fmt.Errorf("write context %q: %w", name, err)
	}
	return nil
}

// saveConfig writes config.yaml AND every context file. Used by `config init`,
// which is creating all of them; everything else should reach for one of the
// two narrower functions above.
func saveConfig(path string, cfg Config) error {
	b, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.MkdirAll(contextsPath(path), 0o750); err != nil {
		return err
	}
	for name, context := range cfg.Contexts {
		contextBytes, err := yaml.Marshal(context)
		if err != nil {
			return fmt.Errorf("encode context %q: %w", name, err)
		}
		contextPath := filepath.Join(contextsPath(path), name+".yaml")
		if err := os.WriteFile(contextPath, append(contextBytes, '\n'), 0o600); err != nil {
			return fmt.Errorf("write context %q: %w", name, err)
		}
	}
	fmt.Printf("saved config: %s\n", path)
	return nil
}
