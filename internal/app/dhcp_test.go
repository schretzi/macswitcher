package app

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseNetworkServiceDevices(t *testing.T) {
	t.Parallel()

	out := `An asterisk (*) denotes that a network service is disabled.
(1) Targus USB-C DV4K Docking Stati
(Hardware Port: Targus USB-C DV4K Docking Stati, Device: en7)

(2) Thunderbolt Bridge
(Hardware Port: Thunderbolt Bridge, Device: bridge0)

(3) Wi-Fi
(Hardware Port: Wi-Fi, Device: en0)

(*4) iPhone USB
(Hardware Port: iPhone USB, Device: en8)
`
	want := map[string]string{
		"Targus USB-C DV4K Docking Stati": "en7",
		"Thunderbolt Bridge":              "bridge0",
		"Wi-Fi":                           "en0",
		"iPhone USB":                      "en8",
	}
	got := parseNetworkServiceDevices(out)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parseNetworkServiceDevices() = %#v, want %#v", got, want)
	}
}

func TestParseNetworkServiceDevicesEmpty(t *testing.T) {
	t.Parallel()

	if got := parseNetworkServiceDevices(""); len(got) != 0 {
		t.Fatalf("parseNetworkServiceDevices(\"\") = %#v, want empty", got)
	}
}

func TestParseDHCPDNSServers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		out  string
		want []string
	}{
		{
			name: "multiple servers",
			out: "dhcp_message_type (uint8): ACK 0x5\n" +
				"domain_name_server (ip_mult): {10.20.30.11, 10.20.30.12, 10.20.30.13}\n" +
				"domain_name (string): example.com\n",
			want: []string{"10.20.30.11", "10.20.30.12", "10.20.30.13"},
		},
		{
			name: "single server",
			out:  "domain_name_server (ip_mult): {192.168.1.1}\n",
			want: []string{"192.168.1.1"},
		},
		{
			name: "no option present",
			out:  "dhcp_message_type (uint8): ACK 0x5\n",
			want: nil,
		},
		{
			name: "empty",
			out:  "",
			want: nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := parseDHCPDNSServers(tc.out)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("parseDHCPDNSServers(%q) = %#v, want %#v", tc.out, got, tc.want)
			}
		})
	}
}

// TestParseDHCPDNSServersRejectsNonAddresses covers the one input on the
// switch path that the NETWORK supplies rather than the operator. The values
// do not stop here: they replace the context's upstreams and are written into
// unbound's forwarders file, which a root-owned resolver then loads.
func TestParseDHCPDNSServersRejectsNonAddresses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		out  string
		want []string
	}{
		{
			name: "plain addresses pass",
			out:  "domain_name_server (ip_mult): {10.20.30.11, 10.20.30.12}",
			want: []string{"10.20.30.11", "10.20.30.12"},
		},
		{
			name: "IPv6 passes",
			out:  "domain_name_server (ip_mult): {2001:db8::1}",
			want: []string{"2001:db8::1"},
		},
		{
			name: "non-addresses are dropped, addresses kept",
			out:  "domain_name_server (ip_mult): {1.1.1.1, not-an-ip, 9.9.9.9}",
			want: []string{"1.1.1.1", "9.9.9.9"},
		},
		{
			name: "an unbound directive smuggled in is dropped",
			out:  "domain_name_server (ip_mult): {1.1.1.1, 9.9.9.9 module-config: iterator}",
			want: []string{"1.1.1.1"},
		},
		{
			name: "nothing usable yields nothing",
			out:  "domain_name_server (ip_mult): {whatever}",
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := parseDHCPDNSServers(tt.out); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("parseDHCPDNSServers() = %v, want %v", got, tt.want)
			}
		})
	}
}

// The bug this field exists to fix: reset_to_dhcp used to imply "and throw
// away the upstreams this context declared". Four of five contexts that set
// both were silently forwarding "." to the local router instead of to the
// resolvers they named.
func TestApplyDNSSourceKeepsFixedUpstreamsByDefault(t *testing.T) {
	// Armed with a stub so the test cannot reconfigure the developer's DNS;
	// see main_test.go for why that is a panic by default.
	stubDNSServiceOps(t, &fakeDNS{
		configured: map[string][]string{"Wi-Fi": nil},
		resolvable: map[string]bool{},
	})

	corporate := []string{"10.20.30.21", "10.20.30.22"}
	ctx := SwitchContext{
		Upstreams: append([]string(nil), corporate...),
		DNS:       ContextDNSConfig{ResetToDHCP: true}, // no upstream_source
	}
	if err := applyDNSSource(cfgWithServices("Wi-Fi"), &ctx); err != nil {
		t.Fatalf("applyDNSSource() error = %v", err)
	}
	if !reflect.DeepEqual(ctx.Upstreams, corporate) {
		t.Errorf("upstreams = %v, want the context's own %v - reset_to_dhcp must not replace them", ctx.Upstreams, corporate)
	}
}

// And the other direction still works when asked for explicitly.
func TestApplyDNSSourceAdoptsDHCPWhenAsked(t *testing.T) {
	t.Parallel()

	ctx := SwitchContext{
		Upstreams: []string{"9.9.9.9"},
		DNS:       ContextDNSConfig{UpstreamSource: upstreamSourceDHCP},
	}
	if normalizeUpstreamSource(ctx.DNS.UpstreamSource) != upstreamSourceDHCP {
		t.Fatalf("normalizeUpstreamSource(%q) did not resolve to dhcp", ctx.DNS.UpstreamSource)
	}
}

func TestNormalizeUpstreamSource(t *testing.T) {
	t.Parallel()

	// Leading/trailing space is deliberate in one case: these values come out
	// of a YAML file and a TUI text field, both of which produce them.
	tests := []struct{ in, want string }{
		{in: "", want: upstreamSourceFixed},
		{in: "fixed", want: upstreamSourceFixed},
		{in: "FIXED", want: upstreamSourceFixed},
		{in: "  dhcp  ", want: upstreamSourceDHCP},
		{in: "DHCP", want: upstreamSourceDHCP},
		// Anything unrecognised falls back to fixed rather than to dhcp:
		// honouring the context's own upstreams is the safe reading of a typo.
		{in: "nope", want: upstreamSourceFixed},
	}
	for _, tt := range tests {
		in, want := tt.in, tt.want
		if got := normalizeUpstreamSource(in); got != want {
			t.Errorf("normalizeUpstreamSource(%q) = %q, want %q", in, got, want)
		}
	}
}

// The journal line has to say which half of the step actually ran: "reset DNS
// to DHCP" on a context that only adopts DHCP's servers would be a lie, and
// the journal is what gets read when a switch has taken the network away.
func TestDNSSourceStepName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		dns    ContextDNSConfig
		want   string
		needed bool
	}{
		{
			name:   "both",
			dns:    ContextDNSConfig{ResetToDHCP: true, UpstreamSource: upstreamSourceDHCP},
			want:   "adopt the offered servers",
			needed: true,
		},
		{
			name:   "reset only",
			dns:    ContextDNSConfig{ResetToDHCP: true},
			want:   "keeping this context's own upstreams",
			needed: true,
		},
		{
			name:   "adopt only",
			dns:    ContextDNSConfig{UpstreamSource: upstreamSourceDHCP},
			want:   "adopt DHCP's offered servers",
			needed: true,
		},
		{name: "neither", dns: ContextDNSConfig{}, want: "set the DNS source", needed: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := SwitchContext{DNS: tt.dns}
			if got := dnsSourceStepName(ctx); !strings.Contains(got, tt.want) {
				t.Errorf("dnsSourceStepName() = %q, want it to mention %q", got, tt.want)
			}
			if got := needsDNSSourceStep(ctx); got != tt.needed {
				t.Errorf("needsDNSSourceStep() = %v, want %v", got, tt.needed)
			}
		})
	}
}
