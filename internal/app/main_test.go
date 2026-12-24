package app

import (
	"fmt"
	"os"
	"testing"
)

// TestMain disarms the launchd action table for the whole test binary.
//
// the TUI's alpaca row takes its label from launchAgentService(), not from
// the Config a test builds, so it always names macswitcher's own live launch
// agent. Executing the tea.Cmd that actionCmd returns therefore ran
// `launchctl bootout` against the operator's actual proxy: every `go test`
// run took the machine off the network, and the failure was invisible in the
// test output because bootout succeeds.
//
// One seam covers it now: daemonActionRunner is the single path from any verb
// to launchd or to a configured command, so there is no second table that
// could be missed.
//
// A test that means to exercise an action must call stubDaemonActions and
// assert on the recorded calls. Anything else panics here, loudly and before
// touching the system, rather than quietly disconnecting the developer.
//
// dnsServiceOps is armed for the same reason and is, if anything, worse:
// preflight's DHCP fallback rewrites the resolvers of EVERY network service
// and relies on a defer to put them back. A test reaching that would
// reconfigure the developer's DNS, and a test that then failed an assertion
// mid-way could leave it reconfigured. Tests must call stubDNSServiceOps.
func TestMain(m *testing.M) {
	daemonActionRunner = armedDaemonActionRunner()
	dnsServiceOps = armedDNSServiceOps()
	ipServiceOps = armedIPServiceOps()
	os.Exit(m.Run())
}

// ipServiceOps is armed for the same reason as dnsServiceOps, and the stakes
// are if anything higher: a test reaching the real implementation would set a
// network service to a static address or back to DHCP on the developer's own
// machine, and a test that then failed mid-way would leave it there. Tests
// must call stubIPServiceOps.
func armedIPServiceOps() ipOps {
	return ipOps{
		setDHCP: func(service string) error {
			panic(fmt.Sprintf(
				"test tried to set %q to DHCP for real; call stubIPServiceOps(t) first", service))
		},
		setManual: func(service, address, netmask, router string) error {
			panic(fmt.Sprintf(
				"test tried to set %q to %s/%s via %s for real; call stubIPServiceOps(t) first",
				service, address, netmask, router))
		},
		address: func(service string) string {
			panic(fmt.Sprintf(
				"test tried to read %q's address from the real machine; call stubIPServiceOps(t) first",
				service))
		},
	}
}

func armedDNSServiceOps() dnsOps {
	return dnsOps{
		get: func(service string) ([]string, error) {
			panic(fmt.Sprintf(
				"test tried to read the DNS servers of %q; call stubDNSServiceOps(t) first",
				service,
			))
		},
		set: func(service string, resolvers []string) error {
			panic(fmt.Sprintf(
				"test tried to set the DNS servers of %q to %v; call stubDNSServiceOps(t) first",
				service, resolvers,
			))
		},
		flush: func() {
			panic("test tried to flush the system DNS cache; call stubDNSServiceOps(t) first")
		},
		resolve: func(host string) error {
			panic(fmt.Sprintf(
				"test tried to resolve %q against the real network; call stubDNSServiceOps(t) first",
				host,
			))
		},
	}
}

func armedDaemonActionRunner() func(string, DaemonConfig, string, daemonActionMode) error {
	return func(name string, cfg DaemonConfig, verb string, _ daemonActionMode) error {
		panic(fmt.Sprintf(
			"test tried to %s %q (label %q, scope %s) for real; call stubDaemonActions(t) first",
			verb, name, cfg.Label, normalizeDaemonScope(cfg.Scope),
		))
	}
}
