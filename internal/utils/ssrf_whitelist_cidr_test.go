package utils

import (
	"net"
	"testing"
)

// The CIDR branch of the whitelist must be evaluated per address: a hostname
// counts as whitelisted only when every answer lies inside a configured range.
// The old "any answer matches" rule let an attacker-controlled name inherit
// whitelist treatment (and the dialer's exemption from restricted-IP checks)
// while another answer pointed at loopback or a metadata address.
func TestSSRFWhitelistContainsIP(t *testing.T) {
	ResetSSRFWhitelistForTest()
	t.Cleanup(ResetSSRFWhitelistForTest)
	SetSSRFWhitelistFromRaw("10.0.0.0/8,2001:db8::/32")

	for _, tc := range []struct {
		ip   string
		want bool
	}{
		{"10.1.2.3", true},
		{"10.255.255.255", true},
		{"2001:db8::1", true},
		{"127.0.0.1", false},
		{"169.254.169.254", false},
		{"192.168.1.1", false},
	} {
		if got := ssrfWhitelistContainsIP(net.ParseIP(tc.ip)); got != tc.want {
			t.Errorf("ssrfWhitelistContainsIP(%s) = %v, want %v", tc.ip, got, tc.want)
		}
	}
}

// A plain domain whitelist entry still matches without DNS so admins can pin a
// host that resolves dynamically, while a CIDR entry alone must not make an
// unrelated name whitelisted.
func TestSSRFWhitelistNameVersusCIDR(t *testing.T) {
	ResetSSRFWhitelistForTest()
	t.Cleanup(ResetSSRFWhitelistForTest)
	SetSSRFWhitelistFromRaw("trusted.example.com,10.0.0.0/8")

	if !isSSRFWhitelistedByName("trusted.example.com") {
		t.Fatal("an explicit host entry must match by name")
	}
	if isSSRFWhitelistedByName("untrusted.example.com") {
		t.Fatal("a CIDR entry must not whitelist an unrelated name by name")
	}
}
