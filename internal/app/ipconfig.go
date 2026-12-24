package app

import (
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"
)

// A context's `network:` block sets each named network service to DHCP or to a
// static address, and it is the first thing a switch does after the stops.
//
// First because everything after it needs an address: the DHCP DNS reset has
// no lease to read, preflight has nothing to resolve with, and a tunnel cannot
// reach its own gateway. And because it is the step most likely to take the
// machine off the network outright, it is the one step that verifies its own
// result before the switch is allowed to continue - a wrong static address
// should cost you an address, not an address plus a resolver plus a proxy.
//
// What it will not do is set an unmentioned service to DHCP. "Not in the list"
// means "leave it alone": a context that configures the Wi-Fi has no business
// reaching into the dock, and the alternative - a context's network block
// implicitly describing every service on the machine - makes every such block
// a declaration about hardware the author may never have seen.

// How long applyNetworkConfig gives an address to appear, and how often it
// looks. DHCP is the slow case; a static address is instant.
var (
	ipAssignTimeout      = 20 * time.Second
	ipAssignPollInterval = 500 * time.Millisecond
)

// ipServiceOps is the only path from this file to the machine's IP
// configuration, and a var for the same reason dnsServiceOps is: a test that
// reached the real implementation would reconfigure the developer's network
// interfaces, and a test that then failed an assertion could leave them that
// way. main_test.go arms it with stubs that panic.
var ipServiceOps = ipServiceOpsExec()

type ipOps struct {
	// setDHCP hands one service back to DHCP.
	setDHCP func(service string) error
	// setManual applies a static address to one service.
	setManual func(service, address, netmask, router string) error
	// address reports the IPv4 address a service currently carries, or "" when
	// it has none. The readback that decides whether the step worked.
	address func(service string) string
}

func ipServiceOpsExec() ipOps {
	return ipOps{
		setDHCP: func(service string) error {
			return runCommand("networksetup", "-setdhcp", service)
		},
		setManual: func(service, address, netmask, router string) error {
			return runCommand("networksetup", "-setmanual", service, address, netmask, router)
		},
		address: serviceIPv4Address,
	}
}

// serviceIPv4Address reads back what a service actually has.
//
// Through `networksetup -getinfo` rather than `ipconfig getifaddr`, because
// this has a service name and getifaddr wants a device - and the translation
// between the two is a second thing that can be wrong at the exact moment the
// network is broken.
func serviceIPv4Address(service string) string {
	out, err := runCommandOutput("networksetup", "-getinfo", service)
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(out, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "IP address:"); ok {
			address := strings.TrimSpace(rest)
			if net.ParseIP(address) != nil {
				return address
			}
		}
	}
	return ""
}

// validateNetworkServiceConfig checks one service's block on its own terms,
// without reference to the machine, so `config validate` can report it.
//
// The address/netmask/router triple is checked against itself: an address and
// a router in different subnets is the single most common way to write a
// static configuration that cannot possibly work, and it is cheap to catch
// here rather than after the machine has gone quiet.
func validateNetworkServiceConfig(cfg NetworkServiceConfig) error {
	mode := normalizeIPv4Mode(cfg.IPv4)
	if strings.TrimSpace(cfg.IPv4) != "" && !isValidIPv4Mode(cfg.IPv4) {
		return fmt.Errorf("ipv4 %q is invalid (must be dhcp or manual)", cfg.IPv4)
	}
	if mode == ipv4ModeDHCP {
		// Rejected rather than ignored: a static address left on a service
		// that is back on DHCP reads, to the next person, as the address the
		// service has.
		for field, value := range map[string]string{
			"address": cfg.Address, "netmask": cfg.Netmask, "router": cfg.Router,
		} {
			if strings.TrimSpace(value) != "" {
				return fmt.Errorf("ipv4 is dhcp but %s is set to %q; remove it or set ipv4: manual", field, value)
			}
		}
		return nil
	}

	address := net.ParseIP(strings.TrimSpace(cfg.Address))
	if address == nil || address.To4() == nil {
		return fmt.Errorf("address %q is not an IPv4 address", cfg.Address)
	}
	mask, err := parseIPv4Netmask(cfg.Netmask)
	if err != nil {
		return err
	}
	router := net.ParseIP(strings.TrimSpace(cfg.Router))
	if router == nil || router.To4() == nil {
		return fmt.Errorf("router %q is not an IPv4 address", cfg.Router)
	}
	if !address.Mask(mask).Equal(router.Mask(mask)) {
		return fmt.Errorf(
			"address %s and router %s are not in the same subnet under netmask %s,"+
				" so this configuration cannot reach its own gateway",
			address, router, net.IP(mask))
	}
	return nil
}

// isValidIPv4Mode reports whether mode (case-insensitive, empty allowed) is
// one of the accepted values.
func isValidIPv4Mode(mode string) bool {
	if strings.TrimSpace(mode) == "" {
		return true
	}
	for _, valid := range validIPv4Modes {
		if strings.EqualFold(mode, valid) {
			return true
		}
	}
	return false
}

// parseIPv4Netmask accepts both spellings people write: 255.255.255.0 and 24.
//
// Both, because both are what gets handed out. A router's web interface says
// 255.255.255.0, a colleague says /24, and refusing either would make the
// field a small puzzle at the moment it is least welcome.
func parseIPv4Netmask(netmask string) (net.IPMask, error) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(netmask), "/"))
	if trimmed == "" {
		return nil, errors.New("netmask is required when ipv4 is manual")
	}
	if prefix, err := strconv.Atoi(trimmed); err == nil {
		if prefix < 0 || prefix > 32 {
			return nil, fmt.Errorf("netmask /%d is out of range for IPv4", prefix)
		}
		return net.CIDRMask(prefix, 32), nil
	}
	ip := net.ParseIP(trimmed)
	if ip == nil || ip.To4() == nil {
		return nil, fmt.Errorf("netmask %q is neither a dotted mask nor a prefix length", netmask)
	}
	mask := net.IPMask(ip.To4())
	if ones, bits := mask.Size(); bits == 0 || ones == 0 && !ip.Equal(net.IPv4zero) {
		return nil, fmt.Errorf("netmask %q is not a contiguous mask", netmask)
	}
	return mask, nil
}

// netmaskForNetworksetup renders a netmask the way networksetup wants it,
// which is the dotted form whatever the config said.
func netmaskForNetworksetup(netmask string) (string, error) {
	mask, err := parseIPv4Netmask(netmask)
	if err != nil {
		return "", err
	}
	return net.IP(mask).String(), nil
}

// resolveServiceName matches a configured service name against the services
// the machine actually has, case-insensitively, and reports whether it is
// present at all.
//
// Case-insensitive because viper lower-cases every map key it loads, so a file
// saying "Wi-Fi" arrives as "wi-fi" - and because expecting anyone to spell
// "Targus USB-C DV4K Docking Stati" correctly by hand is not a reasonable
// thing to expect.
func resolveServiceName(configured string, available []string) (string, bool) {
	want := strings.TrimSpace(configured)
	for _, service := range available {
		if strings.EqualFold(service, want) {
			return service, true
		}
	}
	return "", false
}

// networkConfigFor looks a service's block up case-insensitively.
//
// Required, not a convenience: the config loader lower-cases every map key, so
// a file saying "Wi-Fi" is stored as "wi-fi" - while the service name the
// machine reports, and therefore the name the editor labels its field with, is
// "Wi-Fi". A direct map lookup misses, and the consequence is not a cosmetic
// blank: the editor would show an unconfigured field for a configured service
// and silently drop that configuration on the next save.
func networkConfigFor(network map[string]NetworkServiceConfig, service string) (NetworkServiceConfig, bool) {
	if cfg, ok := network[service]; ok {
		return cfg, true
	}
	for key, cfg := range network {
		if strings.EqualFold(key, service) {
			return cfg, true
		}
	}
	return NetworkServiceConfig{}, false
}

// applyNetworkConfig applies the context's `network:` block.
//
// Services the machine does not have are skipped with a note rather than
// failing the switch: a context describing a dock is perfectly valid on a day
// the dock is not plugged in, which is the whole reason this is keyed per
// service instead of being one setting for "the network".
func applyNetworkConfig(ctx SwitchContext) error {
	if len(ctx.Network) == 0 {
		return nil
	}
	available, err := listNetworkServices()
	if err != nil {
		return fmt.Errorf("list network services: %w", err)
	}

	for _, configured := range sortedServiceKeys(ctx.Network) {
		serviceCfg := ctx.Network[configured]
		if err := validateNetworkServiceConfig(serviceCfg); err != nil {
			return fmt.Errorf("network.%s: %w", configured, err)
		}
		service, present := resolveServiceName(configured, available)
		if !present {
			logf("note: network service %q is not on this machine right now; skipping it\n", configured)
			continue
		}
		if err := applyServiceIPv4(service, serviceCfg); err != nil {
			return err
		}
	}
	return nil
}

// applyServiceIPv4 configures one service and then checks that it took.
func applyServiceIPv4(service string, cfg NetworkServiceConfig) error {
	if normalizeIPv4Mode(cfg.IPv4) == ipv4ModeDHCP {
		logf("setting %s to DHCP\n", service)
		if err := ipServiceOps.setDHCP(service); err != nil {
			return fmt.Errorf("set %s to DHCP: %w", service, err)
		}
		// Any address will do here: which one DHCP hands out is the server's
		// business, and a service that is merely unplugged must not fail the
		// switch - the context said "use DHCP", and it does.
		if address := waitForServiceAddress(service, ""); address == "" {
			logf("warning: %s has no address yet after %s; continuing\n", service, ipAssignTimeout)
		}
		return nil
	}

	netmask, err := netmaskForNetworksetup(cfg.Netmask)
	if err != nil {
		return fmt.Errorf("network.%s: %w", service, err)
	}
	address := strings.TrimSpace(cfg.Address)
	logf("setting %s to %s/%s via %s\n", service, address, netmask, strings.TrimSpace(cfg.Router))
	if err := ipServiceOps.setManual(service, address, netmask, strings.TrimSpace(cfg.Router)); err != nil {
		return fmt.Errorf("set %s to %s: %w", service, address, err)
	}
	// A static address, unlike a leased one, is exactly knowable - so this is
	// a real check rather than a warning, and it is the reason the step runs
	// before DNS and the proxy. Failing here costs an address; failing later
	// would cost an address plus a resolver plus a proxy, on a machine that
	// can no longer be asked what happened.
	if got := waitForServiceAddress(service, address); got != address {
		return fmt.Errorf(
			"set %s to %s but it reports %q after %s; the address may be in use,"+
				" or the service may be disconnected",
			service, address, got, ipAssignTimeout)
	}
	return nil
}

// waitForServiceAddress polls until the service reports want (or any address,
// when want is empty), and returns what it last saw.
func waitForServiceAddress(service, want string) string {
	deadline := time.Now().Add(ipAssignTimeout)
	for {
		got := ipServiceOps.address(service)
		if got != "" && (want == "" || got == want) {
			return got
		}
		if !time.Now().Before(deadline) {
			return got
		}
		time.Sleep(ipAssignPollInterval)
	}
}

// sortedServiceKeys gives the block a stable application order, so a switch
// transcript reads the same way twice.
func sortedServiceKeys(network map[string]NetworkServiceConfig) []string {
	keys := make([]string, 0, len(network))
	for key := range network {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// ---------------------------------------------------------------------------
// The compact form the TUI edits.
//
// A `network:` block is a map of maps, which a flat field list cannot show.
// Rather than a third level of modal, each service gets ONE text field holding
// its whole configuration:
//
//	(empty)                          leave this service alone
//	dhcp                             hand it back to DHCP
//	10.0.0.50/24 via 10.0.0.1         static
//	10.0.0.50/255.255.255.0 via 10.0.0.1
//
// Same bargain as the daemon action fields, which render an argv list as a
// command line: a compact spelling that is quicker to read and to type than
// the structure behind it, with a round-trip test to keep the two honest.

// formatNetworkService renders one service's configuration as that one line.
func formatNetworkService(cfg NetworkServiceConfig) string {
	if normalizeIPv4Mode(cfg.IPv4) == ipv4ModeDHCP {
		if strings.TrimSpace(cfg.IPv4) == "" {
			// Nothing configured at all, which is not the same as "dhcp": an
			// unmentioned service is left alone.
			return ""
		}
		return ipv4ModeDHCP
	}
	netmask := strings.TrimSpace(cfg.Netmask)
	if mask, err := parseIPv4Netmask(netmask); err == nil {
		if ones, _ := mask.Size(); ones > 0 {
			netmask = strconv.Itoa(ones)
		}
	}
	return fmt.Sprintf("%s/%s via %s",
		strings.TrimSpace(cfg.Address), netmask, strings.TrimSpace(cfg.Router))
}

// parseNetworkService is formatNetworkService's inverse. An empty line means
// the service is not configured by this context at all, which the caller
// distinguishes by the returned bool.
func parseNetworkService(line string) (NetworkServiceConfig, bool, error) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return NetworkServiceConfig{}, false, nil
	}
	if strings.EqualFold(trimmed, ipv4ModeDHCP) {
		return NetworkServiceConfig{IPv4: ipv4ModeDHCP}, true, nil
	}

	address, router, found := strings.Cut(trimmed, " via ")
	if !found {
		return NetworkServiceConfig{}, false, fmt.Errorf(
			"%q is neither \"dhcp\" nor \"<address>/<netmask> via <router>\"", line)
	}
	addr, netmask, found := strings.Cut(strings.TrimSpace(address), "/")
	if !found {
		return NetworkServiceConfig{}, false, fmt.Errorf(
			"%q has no netmask; write it as <address>/<netmask> via <router>", line)
	}
	cfg := NetworkServiceConfig{
		IPv4:    ipv4ModeManual,
		Address: strings.TrimSpace(addr),
		Netmask: strings.TrimSpace(netmask),
		Router:  strings.TrimSpace(router),
	}
	if err := validateNetworkServiceConfig(cfg); err != nil {
		return NetworkServiceConfig{}, false, err
	}
	return cfg, true, nil
}
