//go:build darwin && cgo

package main

import "testing"

func TestDNSServiceEligibility(t *testing.T) {
	for _, tc := range []struct {
		name, kind, bsd                   string
		enabled, underlying, scoped, want bool
	}{
		{"ethernet", "Ethernet", "en0", true, false, false, true},
		{"wifi", "IEEE80211", "en12", true, false, false, true},
		{"vpn", "IPSec", "en0", true, false, false, false},
		{"virtual name", "Ethernet", "utun0", true, false, false, false},
		{"nested", "Ethernet", "en0", true, true, false, false},
		{"scoped", "Ethernet", "en0", true, false, true, false},
		{"disabled", "Ethernet", "en0", false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := eligibleDNSService(tc.kind, tc.bsd, tc.enabled, tc.underlying, tc.scoped); got != tc.want {
				t.Fatalf("eligibility = %v, want %v", got, tc.want)
			}
		})
	}
}
