package app

import (
	"errors"
	"fmt"
	"strings"
)

// switchContext switches to args[0]. It is the one code path behind both
// `macswitcher switch <context>` and the TUI's switch modal (which simply
// re-invokes the former in a child process - see runSwitchCmd), so a
// context's dns.reset_to_dhcp setting (read below) takes effect identically
// from either.
func switchContext(cfgPath string, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: macswitcher switch <context>")
	}
	selected := args[0]
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		return err
	}
	ctx, ok := cfg.Contexts[selected]
	if !ok {
		return fmt.Errorf("context %q not found", selected)
	}
	previous := cfg.CurrentContext

	journal := newSwitchJournal(previous, selected)
	upstreamsSyncedEarly := false
	err = func() error {
		// Stops come first, before the DHCP reset and before preflight.
		//
		// The case that forces the order: switching into an office context
		// while the VPN from the previous one is still up. The tunnel owns
		// the default route and its own resolvers, so the DHCP reset gets no
		// lease and preflight resolves nothing - the switch dies at step one
		// having established only that the machine is still on the network it
		// is trying to leave. Everything a context wants gone has to be gone
		// before anything asks the network a question.
		if len(ctx.Apps.Stop) > 0 {
			if err := journal.step("stop the daemons this context wants down", func() error {
				return stopContextDaemons(cfg, ctx)
			}); err != nil {
				return err
			}
		} else {
			journal.skip("stop the daemons this context wants down")
		}
		// The IP configuration comes before every step that needs an address,
		// which is all of them: the DHCP reset has no lease to read without
		// one, preflight has nothing to resolve with, and a tunnel cannot
		// reach its own gateway. See applyNetworkConfig - it is also the one
		// step that verifies its own result, because getting this wrong takes
		// the machine off the network outright.
		if len(ctx.Network) > 0 {
			if err := journal.step("configure the network services' IP addresses", func() error {
				return applyNetworkConfig(ctx)
			}); err != nil {
				return err
			}
		} else {
			journal.skip("configure the network services' IP addresses")
		}
		// Runs next, and unconditionally ahead of everything else that talks
		// to the network: a stale resolver address left over from the
		// PREVIOUS context is exactly what can make preflight, a tunnel, or
		// the upstream rewrite below fail before the new context ever gets a
		// chance to apply its own DNS. See applyDNSSource.
		if needsDNSSourceStep(ctx) {
			if err := journal.step(dnsSourceStepName(ctx), func() error {
				return applyDNSSource(cfg, &ctx)
			}); err != nil {
				return err
			}
		} else {
			journal.skip(dnsSourceStepName(ctx))
		}
		// A context whose DNS goes through the local resolver (unbound) can
		// have its upstreams rewritten to the NEW context's before preflight
		// runs, as long as nothing here depends on the network the machine
		// is still on - which is exactly the case for a context that does
		// not start a VPN. Doing this first means preflight tests what the
		// switch is actually about to leave the machine on, rather than the
		// PREVIOUS context's upstreams still sitting in the resolver -
		// the bug this fixes: switching onto a network whose internal names
		// only the new context's upstreams can answer failed preflight every
		// time, because the resolver was still forwarding to the old
		// network's resolvers and the corporate names the new context needs
		// were never going to resolve through those.
		//
		// A context that starts a VPN keeps the old order (see applyContext):
		// the tunnel has to resolve its own gateway through the resolvers
		// already in place, so rewriting the resolver first would pull that
		// resolution onto upstreams that live behind the tunnel that has not
		// come up yet.
		if !contextStartsTunnel(cfg, ctx) && len(ctx.Upstreams) > 0 {
			if err := journal.step("rewrite unbound's forwarders and restart it", func() error {
				return syncUnboundForwarders(cfg, ctx.Upstreams)
			}); err != nil {
				return err
			}
			upstreamsSyncedEarly = true
		}
		// Preflight is a step of the switch, so it belongs in the journal:
		// "the switch never started because nothing resolved" is a different
		// story from "the switch got half-way", and the report has to be able
		// to tell them apart.
		if err := journal.step("preflight: resolve the names this context needs", func() error {
			return preflight(cfg, ctx, selected)
		}); err != nil {
			return err
		}
		return applyContext(cfgPath, cfg, ctx, selected, journal, upstreamsSyncedEarly)
	}()
	journal.close(err)

	logPath := appendSwitchLog(journal)
	if err != nil {
		reportFailedSwitch(cfgPath, cfg, journal, logPath)
		return err
	}
	logf("switched context to %s\n", selected)
	return nil
}

// reportFailedSwitch is what a failed switch does INSTEAD of rolling back.
//
// The rollback it replaces was a plausible idea that does not survive contact
// with the case it was written for. A switch fails because the machine is on a
// network the target context does not match - and the context it would roll
// back to describes a network the machine is not on either. Coming back to
// "home" while sitting in the office restores a setup that is just as dead,
// having spent the evidence of the failure on the way. Two broken states are
// not better than one, and the second one is harder to reason about because
// half of it was applied twice.
//
// So: leave the machine where it is, say exactly which steps ran and which did
// not, and write a snapshot while the broken state still exists to be
// described. The snapshot is taken automatically rather than left to a flag,
// because the moment it is needed is the moment the operator has no network to
// look up how to ask for it.
func reportFailedSwitch(cfgPath string, cfg Config, journal *switchJournal, logPath string) {
	logf("\nthe switch to %q failed at step: %s\n", journal.To, journal.FailedStep())
	logf("the machine has NOT been rolled back - the previous context describes a network\n")
	logf("this machine is not on either, so restoring it would only hide the evidence.\n")

	if logPath != "" {
		logf("switch log: %s\n", logPath)
	}
	dir, err := writeSnapshot(cfgPath, cfg, snapshotRequest{
		Reason:  fmt.Sprintf("switch %s -> %s failed", journal.From, journal.To),
		Journal: journal,
	})
	if err != nil {
		logf("warning: could not write the diagnostic snapshot: %v\n", err)
		return
	}
	logf("snapshot:   %s\n", dir)
	logf("\nWhen you have a working network again, start with %s/report.md.\n", dir)
}

// applyContext puts the machine into one context.
//
// Every step is recorded in the journal as it runs. That is not instrumentation
// bolted on afterwards: since a failed switch is no longer undone, the record of
// which steps took effect IS the recovery information. "The VPN came up, the
// resolvers were repointed, the proxy was never touched" tells the operator
// where the machine actually stands; an error string alone does not.
//
// Order matters, and not in the obvious way. Every step below depends on DNS
// still working, so nothing may break DNS before the thing that repairs it has
// run:
//
//   - The runtime state is written first because setLocalProxy, unsetLocalProxy
//     and the proxy service all read the current context back off disk to
//     decide whether the filtering proxy is in the path.
//   - Applications run before the upstreams change. A VPN has to resolve its
//     own gateway to connect, and it can only do that through the resolvers of
//     the network the machine is still on. Pointing unbound at the new
//     context's upstreams first is what made a forward context unswitchable:
//     those resolvers live behind the very tunnel that then could not come up,
//     leaving openconnect with "getaddrinfo failed for host vpn.corp.example".
//   - The upstreams and resolvers change once the tunnel that reaches them
//     exists, and only then is DNS checked - by which point the forward proxy's
//     own name is resolvable.
//   - The proxy is changed last, so anything that fails above leaves the
//     machine on the proxy settings it already had rather than half-way onto
//     new ones.
func applyContext(cfgPath string, cfg Config, ctx SwitchContext, name string, journal *switchJournal, upstreamsSyncedEarly bool) error {
	cfg.CurrentContext = name
	if err := journal.step("persist "+name+" as the current context", func() error {
		return saveRuntimeState(cfgPath, ConfigState{CurrentContext: name})
	}); err != nil {
		return err
	}

	if location := strings.TrimSpace(ctx.MacOSNetworkLocation); location != "" {
		_ = journal.step("select the macOS network location "+location, func() error {
			if err := runCommand("scselect", location); err != nil {
				logf("warning: could not switch macOS network location: %v\n", err)
			}
			// Deliberately not returned: a failed scselect warns and the
			// switch goes on, as it always has. The journal still carries
			// the warning through the transcript.
			return nil
		})
	} else {
		journal.skip("select the macOS network location")
	}

	if err := journal.step("start, restart and reload the context's daemons", func() error {
		return startContextDaemons(cfg, ctx)
	}); err != nil {
		return err
	}

	switch {
	case upstreamsSyncedEarly:
		// Already done, before preflight - see switchContext. Redoing it here
		// unconditionally would double-log a step that did not fail and,
		// worse, would mask the case where something between the two steps
		// left the resolver in a different state than this rewrite expects.
		journal.skip("rewrite unbound's forwarders (already applied before preflight)")
	case len(ctx.Upstreams) > 0:
		if err := journal.step("rewrite unbound's forwarders and restart it", func() error {
			return syncUnboundForwarders(cfg, ctx.Upstreams)
		}); err != nil {
			return err
		}
	default:
		journal.skip("rewrite unbound's forwarders")
	}

	if err := journal.step("point the network services at the local resolver", func() error {
		return applyLocalResolverDNS(cfg)
	}); err != nil {
		return err
	}

	_ = journal.step("flush the system DNS cache", func() error {
		flushDNSCache()
		return nil
	})

	if err := journal.step("verify DNS resolves", func() error {
		return checkDNSResolution(ctx)
	}); err != nil {
		return fmt.Errorf("%w\nhint: DNS is not resolving after the switch; fix DNS (check unbound, VPN, network location) and rerun `macswitcher switch %s`", err, name)
	}

	return applyContextProxy(cfgPath, ctx, journal)
}

// applyContextProxy is the last phase of a switch: the proxy, changed only
// once everything it depends on is in place, so a failure above leaves the
// machine on the proxy settings it already had rather than half-way onto new
// ones.
func applyContextProxy(cfgPath string, ctx SwitchContext, journal *switchJournal) error {
	if strings.EqualFold(ctx.ProxyMode, ProxyModeOff) {
		if err := journal.step("unset the local proxy", func() error {
			return unsetLocalProxy(cfgPath)
		}); err != nil {
			return err
		}
		return journal.step("stop the proxy service", func() error {
			if err := serviceStop(); err != nil {
				logf("warning: could not stop proxy service: %v\n", err)
			}
			return nil
		})
	}
	_ = journal.step("restart the proxy service", func() error {
		if err := serviceRestart(); err != nil {
			logf("warning: could not restart proxy service automatically: %v\n", err)
		}
		return nil
	})
	return journal.step("set the local proxy", func() error {
		return setLocalProxy(cfgPath)
	})
}

// syncUnboundForwarders points unbound at the upstream resolvers this
// context wants. Skipped entirely unless unbound.forwarders_file is set.
//
// Failing here aborts the switch. A failed write leaves unbound forwarding to
// the previous network's resolvers, and checkDNSResolution will not catch
// that: public names still resolve through the old upstreams, so the switch
// looks like it worked and only the intranet is gone.
func syncUnboundForwarders(cfg Config, forwarders []string) error {
	if strings.TrimSpace(cfg.Unbound.ForwardersFile) == "" {
		return nil
	}
	if err := writeUnboundForwarders(cfg, forwarders); err != nil {
		return fmt.Errorf("write unbound forwarders: %w", err)
	}
	restartUnboundIfConfigured(cfg)
	return nil
}

// contextStartsTunnel reports whether ctx starts anything that brings up a
// network interface - the signal that DNS still has to work through the OLD
// network's resolvers before this context can do anything, because a tunnel
// has to resolve its own gateway first. Everything else is free to have
// unbound's forwarders rewritten before preflight runs.
//
// Keyed on the daemon's `interface:` rather than on the name "vpn", which is
// what this used to match. The name was a convention nothing enforced: a
// second tunnel called anything else silently got the wrong switch order, and
// the ONE thing that actually mattered - that an interface has to come up -
// was never stated anywhere a reader or a validator could check it.
//
// Restart counts alongside start: a tunnel being restarted is equally down
// while it renegotiates.
func contextStartsTunnel(cfg Config, ctx SwitchContext) bool {
	for _, names := range [][]string{ctx.Apps.Start, ctx.Apps.Restart} {
		for _, name := range names {
			if cfg.Daemons[strings.TrimSpace(name)].isTunnel() {
				return true
			}
		}
	}
	return false
}

func status(cfgPath string) error {
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		return err
	}
	proxyURL, noProxy := proxyEnvValues(cfg)
	ctx := cfg.Contexts[cfg.CurrentContext]
	logf("config: %s\n", cfgPath)
	logf("current_context: %s\n", cfg.CurrentContext)
	logf("macos_network_location: %s\n", ctx.MacOSNetworkLocation)
	logf("proxy_mode: %s\n", ctx.ProxyMode)
	logf("local_proxy: %s\n", proxyURL)
	logf("filter_proxy: %s\n", filterProxyStatusLine(cfg, ctx))
	logf("local_resolver: %s\n", cfg.DNS.LocalResolver)
	logf("unbound_forwarders_file: %s\n", cfg.Unbound.ForwardersFile)
	logf("no_proxy: %s\n", noProxy)
	logf("network_services configured: %d (0 means auto-detect)\n", len(cfg.NetworkServices))
	fmt.Println("service:")
	return serviceStatus()
}

func configValidate(cfgPath string) error { //nolint:gocyclo // TODO: split this up. Left as-is for now because it drives live network/VPN/proxy switching and a refactor needs its own test pass.
	cfg, err := loadConfig(cfgPath)
	if err != nil {
		return err
	}
	critical := make([]string, 0)
	warnings := make([]string, 0)
	daemonWarnings, err := daemonsConfigWarnings(cfgPath)
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("could not check daemons: block for typos: %v", err))
	} else {
		warnings = append(warnings, daemonWarnings...)
	}
	for name, ctx := range cfg.Contexts {
		if isEmptyContext(ctx) {
			continue
		}
		if strings.TrimSpace(ctx.ProxyMode) == "" {
			warnings = append(warnings, fmt.Sprintf("contexts.%s.proxy_mode is empty (recommended: off|direct|forward)", name))
		} else if !isValidProxyMode(ctx.ProxyMode) {
			critical = append(critical, fmt.Sprintf("contexts.%s.proxy_mode %q is invalid (must be off, direct, or forward)", name, ctx.ProxyMode))
		}
		if isForwardProxyMode(ctx.ProxyMode) && ctx.ForwarderProxy == nil {
			critical = append(critical, fmt.Sprintf("contexts.%s.proxy_mode is forward but forwarder_proxy is not configured", name))
		}
		if ctx.ForwarderProxy != nil { //nolint:nestif // TODO: split this up. Left as-is for now because it drives live network/VPN/proxy switching and a refactor needs its own test pass.
			if !isForwardProxyMode(ctx.ProxyMode) {
				warnings = append(warnings, fmt.Sprintf("contexts.%s.forwarder_proxy is configured but proxy_mode is %q; it is only used when proxy_mode is forward", name, ctx.ProxyMode))
			}
			proxy := *ctx.ForwarderProxy
			if err := validateForwarderProxy(proxy); err != nil {
				critical = append(critical, fmt.Sprintf("contexts.%s.forwarder_proxy: %v", name, err))
			}
			if strings.TrimSpace(proxy.PasswordKeychainAccount) == "" {
				warnings = append(warnings, fmt.Sprintf("contexts.%s.forwarder_proxy.password_keychain_account is empty; runtime will fallback to username", name))
			}
			if len(proxy.AuthAllowlist) == 0 {
				warnings = append(warnings, fmt.Sprintf("contexts.%s.forwarder_proxy.auth_allowlist is empty; credentials may be sent to any PAC-selected proxy host", name))
			}
			for _, suffix := range proxy.AuthAllowlist {
				if strings.TrimSpace(suffix) == "*" {
					warnings = append(warnings, fmt.Sprintf("contexts.%s.forwarder_proxy.auth_allowlist contains '*', which is fully permissive", name))
				}
			}
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(proxy.PacFile)), "http://") {
				warnings = append(warnings, fmt.Sprintf("contexts.%s.forwarder_proxy.pac_file uses HTTP; keep auth_allowlist strict to reduce PAC tampering impact", name))
			}
			if reason := forwardUpstreamGap(cfg, ctx); reason != "" {
				critical = append(critical, fmt.Sprintf("contexts.%s.%s", name, reason))
			}
		}
		for _, service := range sortedServiceKeys(ctx.Network) {
			if err := validateNetworkServiceConfig(ctx.Network[service]); err != nil {
				critical = append(critical, fmt.Sprintf("contexts.%s.network.%s: %v", name, service, err))
			}
		}
		if !isValidUpstreamSource(ctx.DNS.UpstreamSource) {
			critical = append(critical, fmt.Sprintf(
				"contexts.%s.dns.upstream_source %q is invalid (must be fixed or dhcp)",
				name, ctx.DNS.UpstreamSource))
		}
		// An empty upstreams list is only a problem when the context says it
		// will supply them itself. With upstream_source: dhcp it is expected -
		// warning there is how an operator learns to distrust the warnings.
		if len(ctx.Upstreams) == 0 && normalizeUpstreamSource(ctx.DNS.UpstreamSource) == upstreamSourceFixed {
			warnings = append(warnings, fmt.Sprintf(
				"contexts.%s.upstreams is empty and dns.upstream_source is fixed, so no forwarders will be written", name))
		}
		// A direct context must leave the PAC to filter_proxy so its generated
		// local-network exceptions cannot drift from local_proxy.no_proxy. A
		// forward context necessarily names the corporate PAC itself.
		if filterProxyAppliesTo(cfg, ctx) && ctx.Alpaca != nil && commandNamesPAC(ctx.Alpaca.Command) {
			warnings = append(warnings, fmt.Sprintf(
				"contexts.%s.alpaca.command names its own PAC (-C) while filter_proxy applies; "+
					"drop the override and let filter_proxy generate it", name,
			))
		}
		validateDaemonReferences(cfg, name, ctx.Apps, &warnings, &critical)
	}

	ctx := cfg.Contexts[cfg.CurrentContext]
	// Checked against the port, not against the config: a filter_proxy block
	// that describes a proxy nobody is running is exactly the state the
	// fail-open PAC hides.
	if filterProxyAppliesTo(cfg, ctx) && !filterProxyListening(cfg) {
		warnings = append(warnings, fmt.Sprintf(
			"filter_proxy is in the path for context %q but nothing is listening on %s%s",
			cfg.CurrentContext, filterProxyAddr(cfg),
			map[bool]string{true: " - traffic goes out unfiltered (fail_open)", false: " - requests will fail"}[cfg.FilterProxy.FailOpen],
		))
	}
	if isForwardProxyMode(ctx.ProxyMode) && ctx.ForwarderProxy != nil {
		account := ctx.ForwarderProxy.PasswordKeychainAccount
		if strings.TrimSpace(account) == "" {
			account = ctx.ForwarderProxy.Username
		}
		if _, err := keychainPasswordGet(ctx.ForwarderProxy.PasswordKeychainService, account); err != nil {
			warnings = append(warnings, "no readable keychain password found for the active forwarder proxy; run macswitcher proxy password-set")
		}
	}

	logf("config: %s\n", cfgPath)
	if len(critical) == 0 && len(warnings) == 0 {
		fmt.Println("validation: OK")
		return nil
	}
	if len(critical) > 0 {
		fmt.Println("critical:")
		for _, c := range critical {
			logf("- %s\n", c)
		}
	}
	if len(warnings) > 0 {
		fmt.Println("warnings:")
		for _, w := range warnings {
			logf("- %s\n", w)
		}
	}
	if len(critical) > 0 {
		return errors.New("config validation failed")
	}
	return nil
}

// forwardUpstreamGap reports why a forward context would never actually reach
// its forwarder proxy, or "" when it would.
//
// This closes a failure that was silent in the worst possible way. alpaca has
// no "always use this upstream" flag: it learns its upstream from a PAC file
// (-C) or from whatever the command line names through {{upstream_proxy}}. A
// context with proxy_mode: forward and a fully populated forwarder_proxy block
// but no pac_file therefore produced `alpaca -l host -p port` and nothing
// else - because buildProxyCommand correctly drops `-C` when there is no PAC to
// name. alpaca then connected DIRECTLY, while the system network services, the
// shell, Docker and launchd were all pointed at it and PROXY_STATE said "on".
// Corporate traffic left the machine outside the proxy it was configured to
// use, and nothing anywhere reported a problem.
//
// Critical rather than a warning: there is no reading of this configuration
// under which it does what it says.
func forwardUpstreamGap(cfg Config, ctx SwitchContext) string {
	if !isForwardProxyMode(ctx.ProxyMode) || ctx.ForwarderProxy == nil {
		return ""
	}
	if strings.TrimSpace(ctx.ForwarderProxy.PacFile) != "" {
		return ""
	}
	// A context may override the global alpaca command; that override is what
	// runProxy would actually use, so it is what gets inspected.
	command := cfg.Alpaca.Command
	if ctx.Alpaca != nil && len(ctx.Alpaca.Command) > 0 {
		command = ctx.Alpaca.Command
	}
	for _, part := range command {
		if strings.Contains(part, "{{upstream_proxy}}") {
			return ""
		}
	}
	return "proxy_mode is forward but nothing tells alpaca about the upstream: " +
		"forwarder_proxy.pac_file is empty and the alpaca command names no {{upstream_proxy}}. " +
		"alpaca would connect directly while the system still points at it"
}

// validateDaemonReferences checks that every name a context's apps: lists
// mention is a daemon that exists and can actually perform that verb.
//
// "Can perform it" is the part worth checking, and it is now answerable: with
// a label, launchctl handles every verb, so the entry is fine by construction.
// Without one, only the verbs it configures a command for are possible - and
// naming a command-less verb used to produce a switch that failed half way
// through rather than a config error before it started.
func validateDaemonReferences(
	cfg Config,
	contextName string,
	apps LifecycleConfig,
	warnings *[]string,
	critical *[]string,
) {
	phases := []struct {
		verb  string
		names []string
	}{
		{verb: actionStop, names: apps.Stop},
		{verb: actionRestart, names: apps.Restart},
		{verb: actionReload, names: apps.Reload},
		{verb: actionStart, names: apps.Start},
	}
	for _, phase := range phases {
		for _, name := range phase.names {
			name = strings.TrimSpace(name)
			if name == "" {
				*warnings = append(*warnings, fmt.Sprintf(
					"contexts.%s.apps.%s contains an empty entry", contextName, phase.verb))
				continue
			}
			daemon, ok := cfg.Daemons[name]
			if !ok {
				*critical = append(*critical, fmt.Sprintf(
					"contexts.%s.apps.%s references %q, which is not defined under daemons",
					contextName, phase.verb, name))
				continue
			}
			if strings.TrimSpace(daemon.Label) != "" {
				continue // launchctl can do every verb
			}
			if _, _, ok := stopStartFallback(daemon, phase.verb); ok {
				continue // restart/reload performed as stop+start
			}
			if len(daemon.command(phase.verb)) == 0 {
				*critical = append(*critical, fmt.Sprintf(
					"contexts.%s.apps.%s references %q, which has no label and no %s: command,"+
						" so there is no way to %s it",
					contextName, phase.verb, name, phase.verb, phase.verb))
			}
		}
	}
}

func isEmptyContext(ctx SwitchContext) bool {
	return ctx.MacOSNetworkLocation == "" &&
		len(ctx.DNS.NetworkServices) == 0 &&
		len(ctx.DNS.Resolvers) == 0 &&
		len(ctx.Upstreams) == 0 &&
		ctx.ProxyMode == "" &&
		ctx.ForwarderProxy == nil &&
		ctx.Alpaca == nil &&
		len(ctx.Apps.Restart) == 0 &&
		len(ctx.Apps.Stop) == 0 &&
		len(ctx.Apps.Start) == 0 &&
		len(ctx.Apps.Reload) == 0 &&
		len(ctx.Network) == 0
}
