package utils

import "testing"

// The port arrives as an unnormalised string, and net.Dial resolves both
// leading zeros ("06379") and service names ("postgresql") to the blocked port.
// A raw string comparison let both bypass the list.
func TestIsRestrictedPortNormalizes(t *testing.T) {
	for _, port := range []string{"6379", "06379", "5432", "postgresql", "22", "ssh"} {
		if !isRestrictedPort(port) {
			t.Errorf("isRestrictedPort(%q) = false, want true", port)
		}
	}
	for _, port := range []string{"", "80", "443", "8080", "6378"} {
		if isRestrictedPort(port) {
			t.Errorf("isRestrictedPort(%q) = true, want false", port)
		}
	}
}
