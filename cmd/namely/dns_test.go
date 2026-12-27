package main

import (
	"reflect"
	"testing"
)

type fakeDNS struct{ values dnsSnapshot }

func (f *fakeDNS) Transaction(fn func(dnsSnapshot) (dnsSnapshot, error)) error {
	next, err := fn(f.values)
	if err == nil {
		f.values = next
	}
	return err
}

func TestDNSOwnershipRestoresManualAndDHCP(t *testing.T) {
	manual := dnsServiceID{"location", "manual"}
	dhcp := dnsServiceID{"location", "dhcp"}
	before := dnsSnapshot{manual: {Present: true, Servers: []string{"192.0.2.1", "192.0.2.2"}}, dhcp: {}}
	f := &fakeDNS{values: before}
	owner := dnsOwner{dir: t.TempDir(), prefs: f}
	if err := owner.acquire(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.values[manual].Servers, []string{"127.0.0.1"}) {
		t.Fatalf("not switched: %#v", f.values)
	}
	if err := owner.restore(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.values, before) {
		t.Fatalf("restored %#v, want %#v", f.values, before)
	}
}
