package app

import (
	"fmt"
	"net"
	"regexp"
	"strings"
)

// Two separate settings live here, and keeping them separate is the point.
//
// dns.reset_to_dhcp hands the machine's DNS back to DHCP before a switch into
// this context starts. dns.upstream_source decides where that switch's
// upstream forwarders come from: the context's own `upstreams:` list
// ("fixed", the default), or the live DHCP lease ("dhcp").
//
// They used to be one flag, and the conflation was expensive. Setting
// reset_to_dhcp also replaced the context's declared upstreams with whatever
// the local router offered - so a VPN context that wanted the reset (because a
// stale resolver stops the tunnel resolving its own gateway) silently lost the
// corporate resolvers it had declared, and forwarded "." to the home router
// instead. Four of five contexts that set both were affected, and nothing
// anywhere reported it: public names still resolved, and only the parts of the
// intranet not covered by a per-domain forward-zone were gone.
//
// It exists for one repeat failure: a resolver address left over from the
// PREVIOUS context (typically a local resolver's loopback alias, which only
// means anything on the network that context describes) survives a location
// change - networksetup does not clear it on its own - and breaks DNS before
// the new context ever gets a chance to repoint it. "Switch to full DHCP,
// then switch contexts" was, until now, two manual steps to remember at
// exactly the moment the network is broken and remembering things is hard.
//
// It is a property of the CONTEXT rather than of the `switch` command (no
// CLI flag) precisely so that every way of triggering a switch - the CLI and
// the TUI's switch modal alike, both of which end up at switchContext -
// applies it the same way, without the operator having to remember a flag at
// the one moment they are least likely to.
//
// With upstream_source: dhcp the detected servers are never written back into
// the context's file: they replace ctx.Upstreams in memory for this one
// switch, so a renumbered DHCP-supplied resolver is reflected on the next
// switch rather than requiring a config edit at all.

// serviceOrderNamePattern and serviceOrderDevicePattern parse the two-line
// stanzas `networksetup -listnetworkserviceorder` prints per service:
//
//	(1) Wi-Fi
//	(Hardware Port: Wi-Fi, Device: en0)
//
// into a service name -> device map. ipconfig only knows devices (en0), not
// network service names (Wi-Fi), so finding a DHCP lease for a service macswitcher
// already has to go through this translation.
var (
	serviceOrderNamePattern   = regexp.MustCompile(`^\(\*?\d+\)\s*(.+)$`)
	serviceOrderDevicePattern = regexp.MustCompile(`Device:\s*([^)]+)\)`)
	// dhcpDNSServerPattern matches ipconfig getpacket's domain_name_server
	// option line, e.g.:
	//   domain_name_server (ip_mult): {10.20.30.11, 10.20.30.12}
	// `ipconfig getoption <device> domain_name_server` looks like the more
	// direct tool for this, but only ever returns the FIRST server in the
	// option - getpacket is what shows every address the router offered.
	dhcpDNSServerPattern = regexp.MustCompile(`domain_name_server[^:]*:\s*\{([^}]*)\}`)
)

// parseNetworkServiceDevices parses `networksetup -listnetworkserviceorder`
// output into a service name -> device map.
func parseNetworkServiceDevices(out string) map[string]string {
	devices := make(map[string]string)
	var pending string
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || strings.HasPrefix(line, "An asterisk"):
			continue
		case strings.HasPrefix(line, "(Hardware Port"):
			if pending != "" {
				if m := serviceOrderDevicePattern.FindStringSubmatch(line); m != nil {
					devices[pending] = strings.TrimSpace(m[1])
				}
				pending = ""
			}
		default:
			if m := serviceOrderNamePattern.FindStringSubmatch(line); m != nil {
				pending = strings.TrimSpace(m[1])
			}
		}
	}
	return devices
}

func networkServiceDevices() (map[string]string, error) {
	out, err := runCommandOutput("networksetup", "-listnetworkserviceorder")
	if err != nil {
		return nil, fmt.Errorf("list network service order: %w", err)
	}
	return parseNetworkServiceDevices(out), nil
}

// parseDHCPDNSServers extracts the domain_name_server DHCP option from
// `ipconfig getpacket <device>` output.
//
// Every entry is checked against net.ParseIP and anything else is dropped.
// This is the one input on the whole switch path that the NETWORK supplies
// rather than the operator, and it does not stop here: the detected servers
// replace the context's upstreams and are written into unbound's forwarders
// file, one per `forward-addr:` line, which a root-owned resolver then loads.
// ipconfig renders the ip_mult option as dotted quads, so nothing malformed is
// expected to arrive - but "expected" is not a guarantee worth resting a
// config-file write on, and a line that is not an address would at best make
// unbound refuse to start.
func parseDHCPDNSServers(out string) []string {
	m := dhcpDNSServerPattern.FindStringSubmatch(out)
	if m == nil {
		return nil
	}
	var servers []string
	for part := range strings.SplitSeq(m[1], ",") {
		candidate := strings.TrimSpace(part)
		if candidate == "" {
			continue
		}
		if net.ParseIP(candidate) == nil {
			logf("note: ignoring %q from the DHCP domain_name_server option: not an IP address\n", candidate)
			continue
		}
		servers = append(servers, candidate)
	}
	return servers
}

func dhcpDNSServersForDevice(device string) ([]string, error) {
	out, err := runCommandOutput("ipconfig", "getpacket", device)
	if err != nil {
		// Normal for a service with no live DHCP lease right now - static
		// configuration, disabled, or simply not connected.
		return nil, fmt.Errorf("read DHCP lease for %s: %w", device, err)
	}
	return parseDHCPDNSServers(out), nil
}

// detectDHCPDNSServers reads the DNS servers DHCP actually handed out on
// every one of services' underlying devices, deduplicated and in service
// order.
//
// Best-effort per device: a service with no live DHCP lease is skipped with
// a note rather than failing the whole detection, since not every
// configured network service is DHCP-driven (or even currently connected).
func detectDHCPDNSServers(services []string) ([]string, error) {
	devices, err := networkServiceDevices()
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var servers []string
	for _, svc := range services {
		device, ok := devices[svc]
		if !ok {
			continue
		}
		ips, err := dhcpDNSServersForDevice(device)
		if err != nil {
			logf("note: no DHCP lease info for %s (%s): %v\n", svc, device, err)
			continue
		}
		for _, ip := range ips {
			if !seen[ip] {
				seen[ip] = true
				servers = append(servers, ip)
			}
		}
	}
	return servers, nil
}

// resetNetworkServicesToDHCP clears any custom DNS servers configured on
// services, handing DNS resolution back to whatever the network's DHCP
// server provides.
func resetNetworkServicesToDHCP(services []string) error {
	for _, svc := range services {
		if err := runCommand("networksetup", "-setdnsservers", svc, "Empty"); err != nil {
			return fmt.Errorf("reset dns for %s to DHCP: %w", svc, err)
		}
	}
	return nil
}

// applyDNSSource is the first DNS step of a switch: hand the resolvers back to
// DHCP if the context asks for it, and resolve where this switch's upstreams
// come from.
//
// Mutates ctx in place because it runs before the early-upstream-sync and
// before preflight (see switchContext), both of which read ctx.Upstreams by
// value - overriding it here is what makes a detected server flow through the
// whole switch without a second, parallel "forwarders" concept.
//
// Never fails the switch over a detection problem: if DHCP's answer cannot be
// read, the context's configured upstreams are kept exactly as they were.
func applyDNSSource(cfg Config, ctx *SwitchContext) error {
	services, err := resolveNetworkServices(cfg)
	if err != nil {
		return err
	}
	if ctx.DNS.ResetToDHCP {
		if err := resetNetworkServicesToDHCP(services); err != nil {
			return err
		}
		flushDNSCache()
	}
	if normalizeUpstreamSource(ctx.DNS.UpstreamSource) != upstreamSourceDHCP {
		// The common case, and now the default: the context said which
		// upstreams it wants and they are used.
		return nil
	}

	detected, err := detectDHCPDNSServers(services)
	if err != nil {
		logf("warning: could not read DHCP-assigned DNS servers, keeping configured upstreams: %v\n", err)
		return nil
	}
	if len(detected) == 0 {
		logf("warning: DHCP offered no DNS servers, keeping configured upstreams\n")
		return nil
	}
	logf("DHCP DNS servers detected: %s\n", strings.Join(detected, ", "))
	ctx.Upstreams = detected
	return nil
}

// dnsSourceStepName is the journal line for that step, which has to say which
// of the two things it actually did - "reset DNS to DHCP" on a context that
// only adopts DHCP's servers would be a lie, and the journal is what an
// operator reads when the switch has just taken the network away.
func dnsSourceStepName(ctx SwitchContext) string {
	reset := ctx.DNS.ResetToDHCP
	useDHCP := normalizeUpstreamSource(ctx.DNS.UpstreamSource) == upstreamSourceDHCP
	switch {
	case reset && useDHCP:
		return "reset DNS to DHCP and adopt the offered servers as upstreams"
	case reset:
		return "reset DNS to DHCP, keeping this context's own upstreams"
	case useDHCP:
		return "adopt DHCP's offered servers as upstreams"
	default:
		return "set the DNS source"
	}
}

// needsDNSSourceStep reports whether either half of the step has anything to
// do, so a context that asks for neither is recorded as skipped rather than
// as a step that ran and changed nothing.
func needsDNSSourceStep(ctx SwitchContext) bool {
	return ctx.DNS.ResetToDHCP ||
		normalizeUpstreamSource(ctx.DNS.UpstreamSource) == upstreamSourceDHCP
}
