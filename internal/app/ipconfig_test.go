package app

import (
	"errors"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

// fakeIP is a scripted machine: what each service currently reports, and what
// was asked of it.
type fakeIP struct {
	// addresses is what each service answers with, consulted on every read.
	addresses map[string]string
	// becomes lets a set take effect: after setManual/setDHCP, the service
	// reports this instead. Absent means the set had no effect, which is how
	// "the address is already in use" is described.
	becomes map[string]string
	setErr  map[string]error
	calls   []string
}

// stubIPServiceOps replaces the package-level ipServiceOps for one test.
//
// A test that calls this must NOT be parallel: the seam is a package
// variable, so two parallel tests overwrite each other's stub and then assert
// on each other's recorded calls. That is not hypothetical - it is what the
// first run of this file did, and the symptom was a "manual" test seeing a
// "dhcp" call it never made.
func stubIPServiceOps(t *testing.T, fake *fakeIP) {
	t.Helper()
	original := ipServiceOps
	ipServiceOps = ipOps{
		setDHCP: func(service string) error {
			fake.calls = append(fake.calls, "dhcp "+service)
			if err := fake.setErr[service]; err != nil {
				return err
			}
			if next, ok := fake.becomes[service]; ok {
				fake.addresses[service] = next
			}
			return nil
		},
		setManual: func(service, address, netmask, router string) error {
			fake.calls = append(fake.calls, strings.Join([]string{"manual", service, address, netmask, router}, " "))
			if err := fake.setErr[service]; err != nil {
				return err
			}
			if next, ok := fake.becomes[service]; ok {
				fake.addresses[service] = next
			}
			return nil
		},
		address: func(service string) string { return fake.addresses[service] },
	}
	t.Cleanup(func() { ipServiceOps = original })
}

// shrinkIPWaits keeps a test that exercises a timeout from taking 20 seconds.
func shrinkIPWaits(t *testing.T) {
	t.Helper()
	origTimeout, origPoll := ipAssignTimeout, ipAssignPollInterval
	ipAssignTimeout, ipAssignPollInterval = 30*time.Millisecond, time.Millisecond
	t.Cleanup(func() { ipAssignTimeout, ipAssignPollInterval = origTimeout, origPoll })
}

func TestParseIPv4Netmask(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in      string
		want    string // dotted form
		wantErr bool
	}{
		{in: "255.255.255.0", want: "255.255.255.0"},
		{in: "24", want: "255.255.255.0"},
		{in: "/24", want: "255.255.255.0"},
		{in: " 16 ", want: "255.255.0.0"},
		{in: "255.255.255.252", want: "255.255.255.252"},
		{in: "32", want: "255.255.255.255"},
		{in: "", wantErr: true},
		{in: "33", wantErr: true},
		{in: "-1", wantErr: true},
		{in: "not-a-mask", wantErr: true},
		{in: "255.0.255.0", wantErr: true}, // not contiguous
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			got, err := parseIPv4Netmask(tt.in)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parseIPv4Netmask(%q) = %v, want an error", tt.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseIPv4Netmask(%q) error = %v", tt.in, err)
			}
			if dotted := net.IP(got).String(); dotted != tt.want {
				t.Errorf("parseIPv4Netmask(%q) = %s, want %s", tt.in, dotted, tt.want)
			}
		})
	}
}

// The subnet check is the one that catches the mistake people actually make:
// an address and a gateway that cannot see each other.
func TestValidateNetworkServiceConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cfg     NetworkServiceConfig
		wantErr string
	}{
		{name: "empty is dhcp", cfg: NetworkServiceConfig{}},
		{name: "dhcp", cfg: NetworkServiceConfig{IPv4: ipv4ModeDHCP}},
		{
			name: "valid manual",
			cfg:  NetworkServiceConfig{IPv4: ipv4ModeManual, Address: "10.0.0.50", Netmask: "255.255.255.0", Router: "10.0.0.1"},
		},
		{
			name: "valid manual with a prefix netmask",
			cfg:  NetworkServiceConfig{IPv4: ipv4ModeManual, Address: "10.0.0.50", Netmask: "24", Router: "10.0.0.1"},
		},
		{
			name:    "router in another subnet",
			cfg:     NetworkServiceConfig{IPv4: ipv4ModeManual, Address: "10.0.0.50", Netmask: "255.255.255.0", Router: "10.0.1.1"},
			wantErr: "same subnet",
		},
		{
			name:    "dhcp with a leftover address",
			cfg:     NetworkServiceConfig{IPv4: ipv4ModeDHCP, Address: "10.0.0.50"},
			wantErr: "remove it or set ipv4: manual",
		},
		{
			name:    "manual without an address",
			cfg:     NetworkServiceConfig{IPv4: ipv4ModeManual, Netmask: "24", Router: "10.0.0.1"},
			wantErr: "not an IPv4 address",
		},
		{
			name:    "manual without a router",
			cfg:     NetworkServiceConfig{IPv4: ipv4ModeManual, Address: "10.0.0.50", Netmask: "24"},
			wantErr: "router",
		},
		{
			name:    "an IPv6 address is not an IPv4 one",
			cfg:     NetworkServiceConfig{IPv4: ipv4ModeManual, Address: "2001:db8::1", Netmask: "24", Router: "10.0.0.1"},
			wantErr: "not an IPv4 address",
		},
		{
			name:    "unknown mode",
			cfg:     NetworkServiceConfig{IPv4: "static"},
			wantErr: "must be dhcp or manual",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validateNetworkServiceConfig(tt.cfg)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("validateNetworkServiceConfig() error = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("validateNetworkServiceConfig() = nil, want an error mentioning %q", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to mention %q", err, tt.wantErr)
			}
		})
	}
}

// Viper lower-cases every map key, so a file saying "Wi-Fi" arrives as
// "wi-fi". Matching has to be case-insensitive or no static configuration
// would ever be applied to anything.
func TestResolveServiceName(t *testing.T) {
	t.Parallel()

	available := []string{"Wi-Fi", "Targus USB-C DV4K Docking Stati", "Thunderbolt Bridge"}
	tests := []struct {
		configured string
		want       string
		wantFound  bool
	}{
		{configured: "Wi-Fi", want: "Wi-Fi", wantFound: true},
		{configured: "wi-fi", want: "Wi-Fi", wantFound: true},
		{configured: "WI-FI", want: "Wi-Fi", wantFound: true},
		{configured: "  wi-fi  ", want: "Wi-Fi", wantFound: true},
		{configured: "targus usb-c dv4k docking stati", want: "Targus USB-C DV4K Docking Stati", wantFound: true},
		{configured: "Ethernet", wantFound: false},
		{configured: "", wantFound: false},
	}
	for _, tt := range tests {
		t.Run(tt.configured, func(t *testing.T) {
			t.Parallel()
			got, found := resolveServiceName(tt.configured, available)
			if found != tt.wantFound || got != tt.want {
				t.Errorf("resolveServiceName(%q) = (%q, %v), want (%q, %v)",
					tt.configured, got, found, tt.want, tt.wantFound)
			}
		})
	}
}

// A static address that does not take is the failure this step exists to
// catch, and it has to fail the switch BEFORE the resolver and the proxy are
// touched - otherwise a wrong address costs all three.
func TestApplyServiceIPv4FailsWhenTheAddressDoesNotTake(t *testing.T) {
	shrinkIPWaits(t)
	fake := &fakeIP{
		addresses: map[string]string{"Wi-Fi": "192.168.1.20"},
		// No `becomes` entry: the set is accepted but the service goes on
		// reporting its old address, which is what a duplicate address looks
		// like from here.
		becomes: map[string]string{},
	}
	stubIPServiceOps(t, fake)

	err := applyServiceIPv4("Wi-Fi", NetworkServiceConfig{
		IPv4: ipv4ModeManual, Address: "10.0.0.50", Netmask: "24", Router: "10.0.0.1",
	})
	if err == nil {
		t.Fatal("applyServiceIPv4() = nil, want an error when the address never appears")
	}
	for _, want := range []string{"10.0.0.50", "192.168.1.20"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q should name both the wanted and the actual address (%q)", err, want)
		}
	}
}

func TestApplyServiceIPv4Manual(t *testing.T) {
	fake := &fakeIP{
		addresses: map[string]string{"Wi-Fi": ""},
		becomes:   map[string]string{"Wi-Fi": "10.0.0.50"},
	}
	stubIPServiceOps(t, fake)

	cfg := NetworkServiceConfig{IPv4: ipv4ModeManual, Address: "10.0.0.50", Netmask: "24", Router: "10.0.0.1"}
	if err := applyServiceIPv4("Wi-Fi", cfg); err != nil {
		t.Fatalf("applyServiceIPv4() error = %v", err)
	}
	// The netmask reaches networksetup in the dotted form whatever the config
	// said, because that is the only form it accepts.
	want := []string{"manual Wi-Fi 10.0.0.50 255.255.255.0 10.0.0.1"}
	if !reflect.DeepEqual(fake.calls, want) {
		t.Errorf("calls = %v, want %v", fake.calls, want)
	}
}

// DHCP cannot be verified the same way - which address the server hands out is
// its business, and an unplugged service must not fail a switch that only
// asked for DHCP.
func TestApplyServiceIPv4DHCPToleratesNoAddress(t *testing.T) {
	shrinkIPWaits(t)
	fake := &fakeIP{addresses: map[string]string{"Wi-Fi": ""}, becomes: map[string]string{}}
	stubIPServiceOps(t, fake)

	if err := applyServiceIPv4("Wi-Fi", NetworkServiceConfig{IPv4: ipv4ModeDHCP}); err != nil {
		t.Fatalf("applyServiceIPv4() error = %v, want nil - DHCP on an unplugged service is not a failure", err)
	}
	if !reflect.DeepEqual(fake.calls, []string{"dhcp Wi-Fi"}) {
		t.Errorf("calls = %v", fake.calls)
	}
}

func TestApplyServiceIPv4ReportsASetFailure(t *testing.T) {
	fake := &fakeIP{
		addresses: map[string]string{"Wi-Fi": ""},
		setErr:    map[string]error{"Wi-Fi": errors.New("networksetup exploded")},
	}
	stubIPServiceOps(t, fake)

	if err := applyServiceIPv4("Wi-Fi", NetworkServiceConfig{IPv4: ipv4ModeDHCP}); err == nil {
		t.Fatal("applyServiceIPv4() swallowed a set failure")
	}
}

// The compact TUI spelling has to survive a round trip, or opening a context
// form and saving it untouched would rewrite the configuration.
func TestNetworkServiceFormRoundTrip(t *testing.T) {
	t.Parallel()

	configs := []NetworkServiceConfig{
		{IPv4: ipv4ModeDHCP},
		{IPv4: ipv4ModeManual, Address: "10.0.0.50", Netmask: "255.255.255.0", Router: "10.0.0.1"},
		{IPv4: ipv4ModeManual, Address: "192.168.1.5", Netmask: "24", Router: "192.168.1.1"},
		{IPv4: ipv4ModeManual, Address: "172.16.4.9", Netmask: "255.255.252.0", Router: "172.16.4.1"},
	}
	for _, cfg := range configs {
		line := formatNetworkService(cfg)
		t.Run(line, func(t *testing.T) {
			t.Parallel()
			got, configured, err := parseNetworkService(line)
			if err != nil {
				t.Fatalf("parseNetworkService(%q) error = %v", line, err)
			}
			if !configured {
				t.Fatalf("parseNetworkService(%q) reported the service as unconfigured", line)
			}
			// The netmask is normalised to a prefix on the way out, so compare
			// what it means rather than how it is spelled.
			wantMask, _ := parseIPv4Netmask(cfg.Netmask)
			gotMask, _ := parseIPv4Netmask(got.Netmask)
			if got.IPv4 != cfg.IPv4 || got.Address != cfg.Address || got.Router != cfg.Router ||
				!reflect.DeepEqual(wantMask, gotMask) {
				t.Errorf("round trip of %#v via %q produced %#v", cfg, line, got)
			}
		})
	}
}

// An empty field means "this context does not configure this service", which
// is NOT the same as dhcp - that distinction is the whole safety property of
// the block.
func TestParseNetworkServiceEmptyMeansUnconfigured(t *testing.T) {
	t.Parallel()

	for _, line := range []string{"", "   "} {
		cfg, configured, err := parseNetworkService(line)
		if err != nil {
			t.Fatalf("parseNetworkService(%q) error = %v", line, err)
		}
		if configured {
			t.Errorf("parseNetworkService(%q) = %#v, want it reported as unconfigured", line, cfg)
		}
	}
	// And an unconfigured service renders back as empty rather than as "dhcp".
	if got := formatNetworkService(NetworkServiceConfig{}); got != "" {
		t.Errorf("formatNetworkService(zero) = %q, want empty", got)
	}
}

func TestParseNetworkServiceRejectsNonsense(t *testing.T) {
	t.Parallel()

	for _, line := range []string{
		"10.0.0.50",                         // no netmask, no router
		"10.0.0.50/24",                      // no router
		"10.0.0.50 via 10.0.0.1",            // no netmask
		"10.0.0.50/24 via 10.0.1.1",         // router in another subnet
		"not-an-ip/24 via 10.0.0.1",         // not an address
		"10.0.0.50/not-a-mask via 10.0.0.1", // not a mask
	} {
		if _, _, err := parseNetworkService(line); err == nil {
			t.Errorf("parseNetworkService(%q) = nil error, want a rejection", line)
		}
	}
}

// A service the machine does not have is skipped, not an error: a context
// describing a dock is valid on a day the dock is not plugged in, which is the
// reason this is keyed per service at all.
func TestApplyNetworkConfigSkipsAbsentServices(t *testing.T) {
	fake := &fakeIP{
		addresses: map[string]string{"Wi-Fi": ""},
		becomes:   map[string]string{"Wi-Fi": "10.0.0.50"},
	}
	stubIPServiceOps(t, fake)

	ctx := SwitchContext{Network: map[string]NetworkServiceConfig{
		// Lower-cased, the way viper delivers it.
		"wi-fi": {IPv4: ipv4ModeManual, Address: "10.0.0.50", Netmask: "24", Router: "10.0.0.1"},
		"dock":  {IPv4: ipv4ModeDHCP},
	}}
	// listNetworkServices shells out to networksetup; this test only cares
	// that an absent service is skipped, so it drives applyServiceIPv4 through
	// the resolution helper instead of the whole machine.
	service, present := resolveServiceName("wi-fi", []string{"Wi-Fi"})
	if !present {
		t.Fatal("wi-fi should resolve against Wi-Fi")
	}
	if err := applyServiceIPv4(service, ctx.Network["wi-fi"]); err != nil {
		t.Fatalf("applyServiceIPv4() error = %v", err)
	}
	if _, present := resolveServiceName("dock", []string{"Wi-Fi"}); present {
		t.Error("dock should not resolve against a machine that only has Wi-Fi")
	}
}

// The config loader lower-cases map keys, so a file saying "Wi-Fi" is stored
// as "wi-fi" while the machine - and the editor field labelled from it - says
// "Wi-Fi". A direct lookup misses, and the consequence is not cosmetic: the
// editor showed an unconfigured field for a configured service and would have
// dropped that configuration on the next save.
func TestNetworkConfigForIsCaseInsensitive(t *testing.T) {
	t.Parallel()

	network := map[string]NetworkServiceConfig{
		"wi-fi":                           {IPv4: ipv4ModeDHCP},
		"targus usb-c dv4k docking stati": {IPv4: ipv4ModeManual, Address: "10.0.0.50", Netmask: "24", Router: "10.0.0.1"},
	}
	tests := []struct {
		service   string
		wantFound bool
		wantMode  string
	}{
		{service: "Wi-Fi", wantFound: true, wantMode: ipv4ModeDHCP},
		{service: "wi-fi", wantFound: true, wantMode: ipv4ModeDHCP},
		{service: "Targus USB-C DV4K Docking Stati", wantFound: true, wantMode: ipv4ModeManual},
		{service: "Thunderbolt Bridge", wantFound: false},
	}
	for _, tt := range tests {
		t.Run(tt.service, func(t *testing.T) {
			t.Parallel()
			got, found := networkConfigFor(network, tt.service)
			if found != tt.wantFound {
				t.Fatalf("networkConfigFor(%q) found = %v, want %v", tt.service, found, tt.wantFound)
			}
			if found && normalizeIPv4Mode(got.IPv4) != tt.wantMode {
				t.Errorf("networkConfigFor(%q) = %#v, want mode %q", tt.service, got, tt.wantMode)
			}
		})
	}
}
