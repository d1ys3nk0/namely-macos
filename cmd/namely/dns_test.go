package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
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

func TestDNSRestorePreservesConcurrentChange(t *testing.T) {
	id := dnsServiceID{"location", "service"}
	f := &fakeDNS{values: dnsSnapshot{id: {Present: true, Servers: []string{"192.0.2.1"}}}}
	owner := dnsOwner{dir: t.TempDir(), prefs: f}
	if err := owner.acquire(); err != nil {
		t.Fatal(err)
	}
	f.values[id] = dnsAddresses{Present: true, Servers: []string{"198.51.100.1"}}
	if err := owner.restore(); err == nil {
		t.Fatal("expected incomplete restoration")
	}
	if got := f.values[id].Servers; !reflect.DeepEqual(got, []string{"198.51.100.1"}) {
		t.Fatalf("overwrote owner change: %v", got)
	}
}

func TestDNSRejectsUnownedLoopback(t *testing.T) {
	id := dnsServiceID{"location", "service"}
	f := &fakeDNS{values: dnsSnapshot{id: {Present: true, Servers: []string{"127.0.0.1"}}}}
	owner := dnsOwner{dir: t.TempDir(), prefs: f}
	if err := owner.acquire(); err == nil {
		t.Fatal("unowned loopback accepted")
	}
}

func TestCommandSwitchesOnlyAfterReadyAndRestoresBeforeStop(t *testing.T) {
	id := dnsServiceID{"location", "service"}
	f := &fakeDNS{values: dnsSnapshot{id: {Present: true, Servers: []string{"192.0.2.1"}}}}
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "boot", nil }}
	d.dns = &dnsOwner{dir: d.dir, prefs: f}
	l := &fakeLaunch{}
	if err := d.command(context.Background(), "start", l); err != nil {
		t.Fatal(err)
	}
	if !localDNS(f.values[id]) {
		t.Fatal("ready service did not own DNS")
	}
	if err := d.command(context.Background(), "stop", l); err != nil {
		t.Fatal(err)
	}
	if got := f.values[id].Servers; !reflect.DeepEqual(got, []string{"192.0.2.1"}) {
		t.Fatalf("DNS not restored: %v", got)
	}
}

func TestDNSReconcilesInterruptedApply(t *testing.T) {
	a, b := dnsServiceID{"loc", "a"}, dnsServiceID{"loc", "b"}
	f := &fakeDNS{values: dnsSnapshot{a: {Present: true, Servers: []string{"192.0.2.1"}}, b: {}}}
	o := dnsOwner{dir: t.TempDir(), prefs: f}
	if err := o.acquire(); err != nil {
		t.Fatal(err)
	}
	f.values[b] = dnsAddresses{} // only one service applied before interruption
	if err := o.restore(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.values[a].Servers, []string{"192.0.2.1"}) || f.values[b].Present {
		t.Fatalf("wrong recovery: %#v", f.values)
	}
}

func TestDisabledBootRestoresDNS(t *testing.T) {
	id := dnsServiceID{"loc", "service"}
	f := &fakeDNS{values: dnsSnapshot{id: {Present: true, Servers: []string{"192.0.2.1"}}}}
	dir := t.TempDir()
	o := dnsOwner{dir: dir, prefs: f}
	if err := o.acquire(); err != nil {
		t.Fatal(err)
	}
	d := controller{dir: dir, boot: func() (string, error) { return "new", nil }, dns: &o}
	if code := runDaemon(context.Background(), d, io.Discard, io.Discard, time.Second, func(context.Context) int { t.Fatal("disabled daemon served"); return 1 }); code != 0 {
		t.Fatalf("boot recovery failed: %d", code)
	}
	if !reflect.DeepEqual(f.values[id].Servers, []string{"192.0.2.1"}) {
		t.Fatal("boot did not restore DNS")
	}
}

type unreadyLaunch struct{ fakeLaunch }

func (l *unreadyLaunch) ready(int) bool { return false }
func TestFailedStartCannotScheduleLateDNSSwitch(t *testing.T) {
	id := dnsServiceID{"loc", "service"}
	f := &fakeDNS{values: dnsSnapshot{id: {Present: true, Servers: []string{"192.0.2.1"}}}}
	dir := t.TempDir()
	o := dnsOwner{dir: dir, prefs: f}
	d := controller{dir: dir, boot: func() (string, error) { return "boot", nil }, dns: &o}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := d.command(ctx, "start", &unreadyLaunch{}); err == nil {
		t.Fatal("unready start succeeded")
	}
	state, err := d.state()
	if err != nil || state.AutoDNS {
		t.Fatalf("late switch enabled: %+v %v", state, err)
	}
	if !reflect.DeepEqual(f.values[id].Servers, []string{"192.0.2.1"}) {
		t.Fatal("failed start changed DNS")
	}
}
func TestStopLeavesDaemonRunningWhenDNSChanged(t *testing.T) {
	id := dnsServiceID{"loc", "service"}
	f := &fakeDNS{values: dnsSnapshot{id: {Present: true, Servers: []string{"192.0.2.1"}}}}
	dir := t.TempDir()
	o := dnsOwner{dir: dir, prefs: f}
	d := controller{dir: dir, boot: func() (string, error) { return "boot", nil }, dns: &o}
	l := &fakeLaunch{}
	if err := d.command(context.Background(), "start", l); err != nil {
		t.Fatal(err)
	}
	f.values[id] = dnsAddresses{Present: true, Servers: []string{"198.51.100.1"}}
	if err := d.command(context.Background(), "stop", l); err == nil {
		t.Fatal("incomplete restore accepted")
	}
	if !l.running {
		t.Fatal("daemon stopped before restore")
	}
}

type splitDNS struct {
	stored, applied dnsSnapshot
	failApply       bool
}

func (f *splitDNS) Transaction(fn func(dnsSnapshot) (dnsSnapshot, error)) error {
	next, err := fn(cloneDNS(f.stored))
	if err != nil {
		return err
	}
	f.stored = cloneDNS(next)
	if f.failApply {
		return errors.New("synthetic apply failure")
	}
	f.applied = cloneDNS(f.stored)
	return nil
}
func TestRestoreRetainsJournalUntilApplySucceeds(t *testing.T) {
	id := dnsServiceID{"loc", "service"}
	before := dnsSnapshot{id: {Present: true, Servers: []string{"192.0.2.1"}}}
	f := &splitDNS{stored: cloneDNS(before), applied: cloneDNS(before)}
	o := dnsOwner{dir: t.TempDir(), prefs: f}
	if err := o.acquire(); err != nil {
		t.Fatal(err)
	}
	f.failApply = true
	if err := o.restore(); err == nil {
		t.Fatal("apply failure was hidden")
	}
	if _, err := os.Stat(filepath.Join(o.dir, "dns-journal.json")); err != nil {
		t.Fatalf("journal lost after apply failure: %v", err)
	}
	if !localDNS(f.applied[id]) {
		t.Fatal("fixture did not preserve old applied state")
	}
	f.failApply = false
	if err := o.restore(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.applied, before) {
		t.Fatalf("retry did not apply restoration: %#v", f.applied)
	}
	if _, err := os.Stat(filepath.Join(o.dir, "dns-journal.json")); !os.IsNotExist(err) {
		t.Fatalf("journal retained after successful apply: %v", err)
	}
}
