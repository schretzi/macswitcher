package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// The two concrete editors: `D` edits the selected row's daemons: entry, `C`
// edits the active context.
//
// Both write through saveConfig, which marshals the whole file. That
// normalises formatting and drops the comments from config.yaml - deliberately
// accepted, because a config the TUI can edit has to be a config the TUI can
// write, and the extensively commented copy lives in
// onboarding/unbound-alpaca/config.yaml, which is where to look things up.
//
// An empty optional field writes nothing. Every struct field carries
// `omitempty`, so "leave it blank and the key stays out of the file" is the
// behaviour rather than a special case - and a generated config does not fill
// up with keys nobody set.

// Field keys, spelled as the YAML they write so the form and the file can be
// read against each other.
const (
	fieldKeyName          = "name"
	fieldKeyLabel         = "label"
	fieldKeyScope         = "scope"
	fieldKeyControl       = "control"
	fieldKeyInterface     = "interface"
	fieldKeyStatusCommand = "status_command"
	fieldKeyRunningCmd    = "running_command"
	fieldKeyUpstreamSrc   = "dns.upstream_source"
	fieldKeyContextName   = "context name"
	fieldKeyProxyMode     = "proxy_mode"
	fieldKeyLocation      = "mac_network_location"
	fieldKeyUpstreams     = "upstreams"
	fieldKeyPreflight     = "preflight_hosts"
)

// boolChoices is how a yes/no setting is offered. A closed list rather than a
// typed value, because "yes", "on" and "1" are all things people type at a
// boolean and none of them are YAML booleans.
var boolChoices = []string{"false", "true"}

// ---------------------------------------------------------------------------
// D - the daemon editor

// openDaemonEditor edits the daemons: entry called name, or creates one when
// name is empty.
//
// Reached from the chooser rather than from the cursor, so any entry can be
// edited and a new one can be added - including the entries the main list
// hides for having nothing in them, which are exactly the ones worth opening.
func (m tuiModel) openDaemonEditor(name string) (tea.Model, tea.Cmd) {
	if name == appAlpaca {
		m.message = "alpaca is macswitcher's own launch agent - its label comes from the binary, not from config"
		m.messageIsErr = true
		return m, nil
	}
	daemon := m.cfg.Daemons[name]

	fields := []formField{
		{
			key: fieldKeyName, kind: fieldText, value: name,
			help: "the key under daemons:, and the name a context uses to refer to it",
		},
		{
			key: fieldKeyLabel, kind: fieldText, value: daemon.Label, optional: true,
			help: "launchd label. Set it and macswitcher drives every action through launchctl; leave it empty and the commands below are the only way to act on this",
		},
		{
			key: fieldKeyScope, kind: fieldChoice, value: daemon.Scope, optional: true,
			choices: []string{"", daemonScopeUser, daemonScopeSystem},
			help:    "user = ~/Library/LaunchAgents (default), system = /Library/LaunchDaemons and sudo",
		},
		{
			key: fieldKeyControl, kind: fieldChoice, value: daemon.Control, optional: true,
			choices: []string{"", controlJob, controlProcess},
			help:    "job = bootstrap/bootout (default), process = kickstart/kill, required for a RunAtLoad=false job",
		},
		{
			key: fieldKeyInterface, kind: fieldText, value: daemon.Interface, optional: true,
			help: "e.g. utun99. Setting it makes this a tunnel: switches wait for it to come up, and to go down",
		},
		{
			key: fieldKeyStatusCommand, kind: fieldText, value: daemon.StatusCommand, optional: true,
			help: "shell command whose output is this row's detail; end it with || echo ... so 'stopped' is not an error",
		},
		{
			key: fieldKeyRunningCmd, kind: fieldText, value: daemon.RunningCommand, optional: true,
			help: "without a label, the only thing that can say whether this is up: exit 0 means running. Runs every 5s, so prefer pgrep",
		},
	}
	for _, verb := range []string{actionStart, actionStop, actionRestart, actionReload} {
		fields = append(fields, formField{
			key: verb, kind: fieldText, optional: true,
			value: joinCommandLine(daemon.command(verb)),
			help:  "command line, split like a shell. Only needed without a label, or to override launchctl",
		})
	}

	title := "new daemon"
	if name != "" {
		title = fmt.Sprintf("daemon %q", name)
	}
	return m.openForm(title, name, fields, m.saveDaemonForm(name)), nil
}

// saveDaemonForm writes the edited entry back. originalName is what it was
// called on the way in, so a rename removes the old key instead of leaving a
// duplicate behind.
func (m tuiModel) saveDaemonForm(originalName string) func([]formField) (string, error) {
	cfgPath := m.cfgPath
	return func(fields []formField) (string, error) {
		name := strings.TrimSpace(fieldByKey(fields, fieldKeyName).value)
		if name == "" {
			return "", errors.New("name is required")
		}
		if strings.ContainsAny(name, " \t/") {
			return "", fmt.Errorf("name %q must be a single word with no slashes", name)
		}

		daemon := DaemonConfig{
			Label:          strings.TrimSpace(fieldByKey(fields, fieldKeyLabel).value),
			Scope:          strings.TrimSpace(fieldByKey(fields, fieldKeyScope).value),
			Control:        strings.TrimSpace(fieldByKey(fields, fieldKeyControl).value),
			Interface:      strings.TrimSpace(fieldByKey(fields, fieldKeyInterface).value),
			StatusCommand:  strings.TrimSpace(fieldByKey(fields, fieldKeyStatusCommand).value),
			RunningCommand: strings.TrimSpace(fieldByKey(fields, fieldKeyRunningCmd).value),
			Start:          splitCommandLine(fieldByKey(fields, actionStart).value),
			Stop:           splitCommandLine(fieldByKey(fields, actionStop).value),
			Restart:        splitCommandLine(fieldByKey(fields, actionRestart).value),
			Reload:         splitCommandLine(fieldByKey(fields, actionReload).value),
		}
		// The same rule the row list applies: an entry that can neither be
		// shown nor acted on is not a daemon, it is a name. Refusing here is
		// kinder than saving something that then silently disappears from the
		// list it was edited in.
		if !daemon.configured() {
			return "", errors.New("give it a label, a status_command, or at least one action command - otherwise there is nothing to show or do")
		}
		if daemon.Label != "" {
			if err := validateDaemonLabel(daemon.Label); err != nil {
				return "", err
			}
		}

		cfg, err := loadConfig(cfgPath)
		if err != nil {
			return "", err
		}
		if cfg.Daemons == nil {
			cfg.Daemons = map[string]DaemonConfig{}
		}
		if originalName != "" && originalName != name {
			delete(cfg.Daemons, originalName)
		}
		cfg.Daemons[name] = daemon
		// Only config.yaml: a daemon edit has no business rewriting eleven
		// context files, which on a real machine are symlinks into other
		// repositories.
		if err := saveGlobalConfig(cfgPath, cfg); err != nil {
			return "", err
		}
		return "saved daemons." + name, nil
	}
}

// ---------------------------------------------------------------------------
// C - the context editor

// openContextEditor edits the context called name, or creates one when name
// is empty.
//
// Any context, not just the active one. Fixing the office context from home is
// the normal case - you notice it is wrong precisely when you cannot switch
// into it - and the editor used to be able to reach only the context you were
// already in.
func (m tuiModel) openContextEditor(name string) (tea.Model, tea.Cmd) {
	ctx := m.cfg.Contexts[name]

	fp := ForwarderProxyConfig{}
	if ctx.ForwarderProxy != nil {
		fp = *ctx.ForwarderProxy
	}
	port := ""
	if fp.Port > 0 {
		port = strconv.Itoa(fp.Port)
	}

	fields := []formField{
		{
			key: fieldKeyContextName, kind: fieldText, value: name,
			help: "the context's name, which is also its file name under contexts/",
		},
		{
			key: fieldKeyProxyMode, kind: fieldChoice, value: ctx.ProxyMode,
			choices: validProxyModes,
			help:    "off removes all proxy settings, direct points at the local proxy, forward adds the upstream below",
		},
		{
			key: fieldKeyLocation, kind: fieldText, value: ctx.MacOSNetworkLocation, optional: true,
			help: "macOS network location to select (scselect). Empty leaves it unchanged",
		},
		{
			key: fieldKeyUpstreams, kind: fieldText, list: true, optional: true,
			value: strings.Join(ctx.Upstreams, ", "),
			help:  "comma-separated resolvers written into unbound's forwarders file. Used unless dns.upstream_source is dhcp",
		},
		{
			key: "dns.resolvers", kind: fieldText, list: true, optional: true,
			value: strings.Join(ctx.DNS.Resolvers, ", "),
			help:  "what the network services are pointed at. Empty falls back to dns.local_resolver",
		},
		{
			key: "dns.check_host", kind: fieldText, value: ctx.DNS.CheckHost, optional: true,
			help: "the name a switch resolves to prove DNS works. Point it at an intranet name on a network that resolves nothing public",
		},
		{
			key: "dns.search_domains", kind: fieldText, list: true, optional: true,
			value: strings.Join(ctx.DNS.SearchDomains, ", "),
			help:  "DNS search list. Always applied, so leaving it empty CLEARS whatever the last context set",
		},
		{
			key: "dns.reset_to_dhcp", kind: fieldChoice, value: strconv.FormatBool(ctx.DNS.ResetToDHCP),
			choices: boolChoices,
			help:    "clear the resolvers back to DHCP before the switch starts - set it where a stale resolver would block the tunnel",
		},
		{
			key: fieldKeyUpstreamSrc, kind: fieldChoice, optional: true,
			value:   ctx.DNS.UpstreamSource,
			choices: append([]string{""}, validUpstreamSources...),
			help:    "where this switch's forwarders come from: fixed (the upstreams above, the default) or dhcp (whatever the lease offers)",
		},
		{
			key: fieldKeyPreflight, kind: fieldText, list: true, optional: true,
			value: strings.Join(ctx.PreflightHosts, ", "),
			help:  "names that must resolve BEFORE the switch starts - usually the VPN gateway",
		},
		{
			key: "forwarder_proxy.proxy_server", kind: fieldText, value: fp.ProxyServer, optional: true,
			help: "upstream proxy host. Required when proxy_mode is forward",
		},
		{
			key: "forwarder_proxy.port", kind: fieldText, value: port, optional: true,
			help: "upstream proxy port",
		},
		{
			key: "forwarder_proxy.username", kind: fieldText, value: fp.Username, optional: true,
			help: "username for the upstream proxy",
		},
		{
			key: "forwarder_proxy.password_keychain_service", kind: fieldText, optional: true,
			value: fp.PasswordKeychainService,
			help:  "Keychain service holding the password. The password itself is never stored here - use `macswitcher proxy password-set`",
		},
		{
			key: "forwarder_proxy.pac_file", kind: fieldText, value: fp.PacFile, optional: true,
			help: "corporate PAC URL. REQUIRED in forward mode, or alpaca has no upstream and connects directly",
		},
		{
			key: "forwarder_proxy.auth_allowlist", kind: fieldText, list: true, optional: true,
			value: strings.Join(fp.AuthAllowlist, ", "),
			help:  "hosts alpaca may send credentials to. Empty means any PAC-selected proxy",
		},
	}
	// One field per network service: the ones the machine has right now, plus
	// any the context already names so a dock that is unplugged today does not
	// quietly lose its configuration when the form is saved.
	for _, service := range editableNetworkServices(ctx) {
		// Case-insensitive: the field is labelled with the machine's spelling
		// ("Wi-Fi") while the config stores the loader's ("wi-fi"), and a
		// direct lookup would show a configured service as unconfigured and
		// then drop it on save. See networkConfigFor.
		serviceCfg, _ := networkConfigFor(ctx.Network, service)
		fields = append(fields, formField{
			key: "network." + service, kind: fieldText, optional: true,
			value: formatNetworkService(serviceCfg),
			help:  "empty = leave this service alone; or \"dhcp\"; or \"10.0.0.50/24 via 10.0.0.1\"",
		})
	}
	// The four action lists, each offered only the daemons that can actually
	// perform that verb. apps.stop comes first because that is the order a
	// switch runs them in: stops before anything touches the network, the rest
	// after the location has changed.
	for _, verb := range []string{actionStop, actionRestart, actionReload, actionStart} {
		candidates := daemonVerbCandidates(m.cfg, verb)
		picked := make(map[string]bool, len(candidates))
		for _, chosen := range contextVerbNames(ctx, verb) {
			picked[strings.TrimSpace(chosen)] = true
		}
		help := "space to toggle, enter to accept"
		if verb == actionStop {
			help = "stopped BEFORE the switch touches the network - put a VPN here or DHCP gets no lease"
		}
		fields = append(fields, formField{
			key: "apps." + verb, kind: fieldPick, optional: true,
			choices: candidates, picked: picked, help: help,
		})
	}

	title := "new context"
	if name != "" {
		title = fmt.Sprintf("context %q", name)
	}
	return m.openForm(title, name, fields, m.saveContextForm(name)), nil
}

// contextVerbNames is the context's existing list for verb.
func contextVerbNames(ctx SwitchContext, verb string) []string {
	switch verb {
	case actionStart:
		return ctx.Apps.Start
	case actionStop:
		return ctx.Apps.Stop
	case actionRestart:
		return ctx.Apps.Restart
	case actionReload:
		return ctx.Apps.Reload
	default:
		return nil
	}
}

func (m tuiModel) saveContextForm(originalName string) func([]formField) (string, error) {
	cfgPath := m.cfgPath
	return func(fields []formField) (string, error) {
		name, err := contextNameFromFields(fields)
		if err != nil {
			return "", err
		}
		cfg, err := loadConfig(cfgPath)
		if err != nil {
			return "", err
		}
		ctx := cfg.Contexts[originalName]

		ctx.ProxyMode = strings.TrimSpace(fieldByKey(fields, fieldKeyProxyMode).value)
		ctx.MacOSNetworkLocation = strings.TrimSpace(fieldByKey(fields, fieldKeyLocation).value)
		ctx.Upstreams = fieldByKey(fields, fieldKeyUpstreams).listValues()
		ctx.PreflightHosts = fieldByKey(fields, fieldKeyPreflight).listValues()
		ctx.DNS.Resolvers = fieldByKey(fields, "dns.resolvers").listValues()
		ctx.DNS.CheckHost = strings.TrimSpace(fieldByKey(fields, "dns.check_host").value)
		ctx.DNS.SearchDomains = fieldByKey(fields, "dns.search_domains").listValues()
		ctx.DNS.ResetToDHCP = fieldByKey(fields, "dns.reset_to_dhcp").value == "true"
		ctx.DNS.UpstreamSource = strings.TrimSpace(fieldByKey(fields, fieldKeyUpstreamSrc).value)
		if !isValidUpstreamSource(ctx.DNS.UpstreamSource) {
			return "", fmt.Errorf("dns.upstream_source %q is invalid (must be fixed or dhcp)", ctx.DNS.UpstreamSource)
		}
		network, err := networkFromFields(fields)
		if err != nil {
			return "", err
		}
		ctx.Network = network
		ctx.Apps = LifecycleConfig{
			Stop:    fieldByKey(fields, "apps."+actionStop).pickedList(),
			Restart: fieldByKey(fields, "apps."+actionRestart).pickedList(),
			Reload:  fieldByKey(fields, "apps."+actionReload).pickedList(),
			Start:   fieldByKey(fields, "apps."+actionStart).pickedList(),
		}

		forwarder, err := forwarderProxyFromFields(fields, ctx.ForwarderProxy)
		if err != nil {
			return "", err
		}
		ctx.ForwarderProxy = forwarder

		// The same check `config validate` and `proxy run` apply, here rather
		// than two commands later: a forward context with no upstream starts
		// cleanly and connects directly, which is invisible from every angle.
		if gap := forwardUpstreamGap(cfg, ctx); gap != "" {
			return "", fmt.Errorf("%s", gap)
		}

		renamed := originalName != "" && originalName != name
		if err := renameContextFiles(cfgPath, &cfg, originalName, name); err != nil {
			return "", err
		}
		cfg.Contexts[name] = ctx
		// Only this one context's file. Contexts are `yaml:"-"` in Config, so
		// config.yaml carries none of this and does not need rewriting either.
		if err := saveContextFile(cfgPath, name, ctx); err != nil {
			return "", err
		}
		if renamed {
			if err := saveRuntimeState(cfgPath, ConfigState{CurrentContext: cfg.CurrentContext}); err != nil {
				return "", err
			}
		}
		return "saved context " + name, nil
	}
}

// networkFromFields collects the one-field-per-service lines back into a
// `network:` block, or nil when every one of them was left empty.
//
// nil rather than an empty map, because the distinction is load-bearing: a
// context with no network block touches no service, and an empty map would
// serialise as `network: {}` - a declaration that says nothing but looks like
// one that does.
func networkFromFields(fields []formField) (map[string]NetworkServiceConfig, error) {
	network := map[string]NetworkServiceConfig{}
	for _, field := range fields {
		service, isNetwork := strings.CutPrefix(field.key, "network.")
		if !isNetwork {
			continue
		}
		serviceCfg, configured, err := parseNetworkService(field.value)
		if err != nil {
			return nil, fmt.Errorf("network.%s: %w", service, err)
		}
		if configured {
			network[service] = serviceCfg
		}
	}
	if len(network) == 0 {
		return nil, nil
	}
	return network, nil
}

// forwarderProxyFromFields assembles the optional forwarder_proxy block, or
// returns nil when the form left all of it empty.
//
// previous carries one value forward that the form does not show:
// password_keychain_account. It defaults to username, and a field for it would
// mostly be a way to get the two out of step - but a config that set it
// explicitly must not lose it to an editor that never asked.
func forwarderProxyFromFields(fields []formField, previous *ForwarderProxyConfig) (*ForwarderProxyConfig, error) {
	fp := ForwarderProxyConfig{
		ProxyServer:             strings.TrimSpace(fieldByKey(fields, "forwarder_proxy.proxy_server").value),
		Username:                strings.TrimSpace(fieldByKey(fields, "forwarder_proxy.username").value),
		PasswordKeychainService: strings.TrimSpace(fieldByKey(fields, "forwarder_proxy.password_keychain_service").value),
		PacFile:                 strings.TrimSpace(fieldByKey(fields, "forwarder_proxy.pac_file").value),
		AuthAllowlist:           fieldByKey(fields, "forwarder_proxy.auth_allowlist").listValues(),
	}
	if portText := strings.TrimSpace(fieldByKey(fields, "forwarder_proxy.port").value); portText != "" {
		port, err := strconv.Atoi(portText)
		if err != nil || port <= 0 {
			return nil, fmt.Errorf("forwarder_proxy.port %q is not a positive number", portText)
		}
		fp.Port = port
	}
	if previous != nil {
		fp.PasswordKeychainAccount = previous.PasswordKeychainAccount
	}
	if fp.ProxyServer == "" && fp.Port == 0 && fp.Username == "" && fp.PacFile == "" {
		return nil, nil
	}
	return &fp, nil
}

// contextNameFromFields validates the name the form carries. It becomes a file
// name under contexts/, so it has to be a single path element - anything else
// would write outside that directory.
func contextNameFromFields(fields []formField) (string, error) {
	name := strings.TrimSpace(fieldByKey(fields, fieldKeyContextName).value)
	if name == "" {
		return "", errors.New("the context needs a name")
	}
	if name != filepath.Base(name) || strings.ContainsAny(name, " \t") {
		return "", fmt.Errorf("context name %q must be a single word with no slashes", name)
	}
	return name, nil
}

// renameContextFiles moves a context from one name to the other: the map
// entry, the file on disk, and current_context if it pointed at the old name.
//
// saveConfig writes a file per context but removes none, so without the unlink
// the old file is picked up again on the next load and the rename looks like a
// copy. And current_context points at a NAME, so leaving it behind makes the
// very next command fail with "current_context does not exist".
func renameContextFiles(cfgPath string, cfg *Config, from, to string) error {
	if from == "" || from == to {
		return nil
	}
	delete(cfg.Contexts, from)
	oldFile := filepath.Join(contextsPath(cfgPath), from+".yaml")
	if err := os.Remove(oldFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing the old context file %s: %w", oldFile, err)
	}
	if cfg.CurrentContext == from {
		cfg.CurrentContext = to
	}
	return nil
}

// ---------------------------------------------------------------------------
// Command lines

// splitCommandLine turns a typed command line into argv, honouring single and
// double quotes so an AppleScript argument survives being typed as one.
//
// Not a shell: no expansion, no operators, no globbing. That is the point -
// the value becomes argv and is executed WITHOUT a shell, so anything that
// looked like shell syntax would be a lie. A command that really needs a shell
// asks for one as `sh -c '...'`, which this splits into three arguments
// exactly as written.
//
// Inside double quotes a backslash escapes the next character, which is the
// only reason this is more than a splitter: without it an argument containing
// both quote characters could not be written down at all, and joinCommandLine
// has to be able to render ANY argv the config already holds. Inside single
// quotes nothing is special, matching the shell convention people expect.
func splitCommandLine(line string) []string {
	var (
		argv    []string
		current strings.Builder
		quote   rune
		escaped bool
		started bool
	)
	flush := func() {
		if started {
			argv = append(argv, current.String())
			current.Reset()
			started = false
		}
	}
	for _, r := range line {
		switch {
		case escaped:
			current.WriteRune(r)
			escaped = false
			started = true
		case quote == '"' && r == '\\':
			escaped = true
		case quote != 0:
			if r == quote {
				quote = 0
				continue
			}
			current.WriteRune(r)
			started = true
		case r == '\'' || r == '"':
			quote = r
			// An empty quoted string is still an argument.
			started = true
		case r == ' ' || r == '\t':
			flush()
		default:
			current.WriteRune(r)
			started = true
		}
	}
	flush()
	return argv
}

// joinCommandLine renders argv into a line splitCommandLine parses back to the
// same thing. Total by construction: every argv the config can hold has to be
// editable, or opening a form and saving it untouched would rewrite the
// command.
//
// The quoting is chosen per argument to stay readable, since this is what the
// operator sees and edits: single quotes around anything holding a double
// quote (the AppleScript case), double quotes otherwise, and backslash escapes
// only for the rare argument carrying both.
func joinCommandLine(argv []string) string {
	parts := make([]string, 0, len(argv))
	for _, arg := range argv {
		hasSingle := strings.Contains(arg, "'")
		hasDouble := strings.Contains(arg, `"`)
		switch {
		case arg == "":
			parts = append(parts, `''`)
		case !hasSingle && !hasDouble && !strings.ContainsAny(arg, " \t"):
			parts = append(parts, arg)
		case hasDouble && !hasSingle:
			parts = append(parts, "'"+arg+"'")
		case hasSingle && !hasDouble:
			parts = append(parts, `"`+arg+`"`)
		default:
			escaped := strings.ReplaceAll(arg, `\`, `\\`)
			escaped = strings.ReplaceAll(escaped, `"`, `\"`)
			parts = append(parts, `"`+escaped+`"`)
		}
	}
	return strings.Join(parts, " ")
}

// editableNetworkServices is the set of network services the context editor
// offers a field for: the ones this machine has, plus any the context already
// names.
//
// The union matters. Offering only what is present would silently drop a
// dock's static address the first time the form was saved on a day the dock
// was not plugged in - and the context is the one place that configuration
// lives. Offering only what the context names would make adding a service
// impossible from the editor at all.
func editableNetworkServices(ctx SwitchContext) []string {
	seen := map[string]bool{}
	var services []string
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || seen[strings.ToLower(name)] {
			return
		}
		seen[strings.ToLower(name)] = true
		services = append(services, name)
	}
	// Present services first and in the machine's own order, which is the
	// service order macOS applies - the one worth seeing at the top.
	if available, err := listNetworkServices(); err == nil {
		for _, service := range available {
			add(service)
		}
	}
	for _, service := range sortedServiceKeys(ctx.Network) {
		add(service)
	}
	return services
}
