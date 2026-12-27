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

func TestDNSApplyRetriesWithoutChanges(t *testing.T) {
	commits, applies := 0, 0
	err := finishDNSPreferences(false, func() error { commits++; return nil }, func() error { applies++; return nil })
	if err != nil || commits != 0 || applies != 1 {
		t.Fatalf("err=%v commits=%d applies=%d", err, commits, applies)
	}
}

func TestNullDNSConfigurationRequiresEmptyRawDictionary(t *testing.T) {
	for _, tc := range []struct {
		fixture int
		want    bool
	}{
		{0, true},  // present, empty DNS dictionary
		{1, false}, // DNS contains an entry
		{2, false}, // DNS absent
		{3, false}, // service absent
		{4, false}, // malformed DNS
		{5, false}, // malformed service
		{6, false}, // malformed root
	} {
		if got := testRawEmptyDNS(tc.fixture); got != tc.want {
			t.Errorf("fixture %d: got %v, want %v", tc.fixture, got, tc.want)
		}
	}
}
