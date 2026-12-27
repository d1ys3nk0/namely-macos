package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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
	state, err := d.state()
	if err != nil || !state.RuntimeWanted || state.AutoDNS {
		t.Fatalf("pending stop should keep serving with reconciliation disabled: %+v %v", state, err)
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

type failAfterCommitDNS struct {
	fakeDNS
	failNext bool
}

func (f *failAfterCommitDNS) Transaction(fn func(dnsSnapshot) (dnsSnapshot, error)) error {
	if err := f.fakeDNS.Transaction(fn); err != nil {
		return err
	}
	if f.failNext {
		f.failNext = false
		return errors.New("synthetic error after commit")
	}
	return nil
}

func TestFailedStartRestoresNewDNSOwnership(t *testing.T) {
	for _, failure := range []string{"preferences", "state"} {
		t.Run(failure, func(t *testing.T) {
			id := dnsServiceID{"loc", "service"}
			before := dnsSnapshot{id: {Present: true, Servers: []string{"192.0.2.1"}}}
			f := &failAfterCommitDNS{fakeDNS: fakeDNS{values: cloneDNS(before)}, failNext: failure == "preferences"}
			dir := t.TempDir()
			o := dnsOwner{dir: dir, prefs: f}
			d := controller{dir: dir, boot: func() (string, error) { return "boot", nil }, dns: &o}
			d.syncDir = func(dir string) error {
				if failure == "state" && localDNS(f.values[id]) {
					state, err := os.ReadFile(filepath.Join(dir, "state.json"))
					if err != nil {
						return err
					}
					if strings.Contains(string(state), `"autoDNS":true`) {
						return errors.New("synthetic AutoDNS persistence failure")
					}
				}
				return syncDNSDir(dir)
			}
			if err := d.command(context.Background(), "start", &fakeLaunch{}); err == nil {
				t.Fatal("start accepted a failed transaction")
			}
			if !reflect.DeepEqual(f.values, before) {
				t.Fatalf("failed start left DNS at %#v", f.values)
			}
			state, err := d.state()
			if err != nil || state.AutoDNS {
				t.Fatalf("failed start allowed reacquisition: %+v %v", state, err)
			}
		})
	}
}

func TestStopRetiresRestoredLocationsAcrossRetries(t *testing.T) {
	a, b := dnsServiceID{"first", "service"}, dnsServiceID{"second", "service"}
	original := dnsAddresses{Present: true, Servers: []string{"192.0.2.1"}}
	f := &fakeDNS{values: dnsSnapshot{a: original}}
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "boot", nil }}
	d.dns = &dnsOwner{dir: d.dir, prefs: f}
	l := &fakeLaunch{}
	ctx := context.Background()
	if err := d.command(ctx, "start", l); err != nil {
		t.Fatal(err)
	}
	ownedA := f.values[a]
	f.values = dnsSnapshot{b: {}}
	if err := d.command(ctx, "start", l); err != nil {
		t.Fatal(err)
	}
	if err := d.command(ctx, "stop", l); err == nil || !l.running || f.values[b].Present {
		t.Fatalf("expected partial restoration while continuing to serve: %v, %v, %#v", err, l.running, f.values)
	}
	f.values = dnsSnapshot{a: ownedA}
	if err := d.command(ctx, "stop", l); err != nil || l.running || !reflect.DeepEqual(f.values[a], original) {
		t.Fatalf("expected completed restoration: %v, %v, %#v", err, l.running, f.values)
	}
}

func TestFailedRestartPreservesPriorDNSOwnership(t *testing.T) {
	a, b := dnsServiceID{"loc", "a"}, dnsServiceID{"loc", "b"}
	original := dnsAddresses{Present: true, Servers: []string{"192.0.2.1"}}
	f := &failAfterCommitDNS{fakeDNS: fakeDNS{values: dnsSnapshot{a: original}}}
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "boot", nil }}
	d.dns = &dnsOwner{dir: d.dir, prefs: f}
	l := &fakeLaunch{}
	ctx := context.Background()
	if err := d.command(ctx, "start", l); err != nil {
		t.Fatal(err)
	}
	f.values[b] = dnsAddresses{}
	f.failNext = true
	if err := d.command(ctx, "restart", l); err == nil {
		t.Fatal("restart accepted a failed transaction")
	}
	if !localDNS(f.values[a]) || f.values[b].Present {
		t.Fatalf("restart changed prior ownership or retained new ownership: %#v", f.values)
	}
	if err := d.command(ctx, "stop", l); err != nil || !reflect.DeepEqual(f.values[a], original) {
		t.Fatalf("stop did not restore the prior ownership: %v, %#v", err, f.values)
	}
}

func TestFailedStartReportsIncompleteRollback(t *testing.T) {
	id := dnsServiceID{"loc", "service"}
	before := dnsSnapshot{id: {Present: true, Servers: []string{"192.0.2.1"}}}
	f := &splitDNS{stored: cloneDNS(before), applied: cloneDNS(before), failApply: true}
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "boot", nil }}
	d.dns = &dnsOwner{dir: d.dir, prefs: f}
	l := &fakeLaunch{}
	ctx := context.Background()
	if err := d.command(ctx, "start", l); err == nil || !strings.Contains(err.Error(), "rollback incomplete") {
		t.Fatalf("start did not report incomplete rollback: %v", err)
	}
	f.failApply = false
	if err := d.command(ctx, "stop", l); err != nil || !reflect.DeepEqual(f.applied, before) {
		t.Fatalf("stop did not complete rollback: %v, %#v", err, f.applied)
	}
}

func TestStopRequiresDurableFenceBeforeChangingDNS(t *testing.T) {
	id := dnsServiceID{"loc", "service"}
	f := &fakeDNS{values: dnsSnapshot{id: {}}}
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "boot", nil }}
	d.dns = &dnsOwner{dir: d.dir, prefs: f}
	l := &fakeLaunch{}
	ctx := context.Background()
	if err := d.command(ctx, "start", l); err != nil {
		t.Fatal(err)
	}
	d.syncDir = func(string) error { return errors.New("synthetic fence persistence failure") }
	if err := d.command(ctx, "stop", l); err == nil || !l.running || !localDNS(f.values[id]) {
		t.Fatalf("stop proceeded without a durable fence: %v, %v, %#v", err, l.running, f.values)
	}
	d.syncDir = nil
	if err := d.command(ctx, "stop", l); err != nil || l.running || f.values[id].Present {
		t.Fatalf("stop did not converge on retry: %v, %v, %#v", err, l.running, f.values)
	}
}

func TestFailedRestartRestoresAlreadyJournaledDNS(t *testing.T) {
	a, b := dnsServiceID{"loc", "a"}, dnsServiceID{"loc", "b"}
	original := dnsAddresses{Present: true, Servers: []string{"192.0.2.1"}}
	f := &failAfterCommitDNS{fakeDNS: fakeDNS{values: dnsSnapshot{a: original, b: {}}}}
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "boot", nil }}
	d.dns = &dnsOwner{dir: d.dir, prefs: f}
	l := &fakeLaunch{}
	ctx := context.Background()
	if err := d.command(ctx, "start", l); err != nil {
		t.Fatal(err)
	}
	f.values[a] = original
	f.failNext = true
	if err := d.command(ctx, "restart", l); err == nil {
		t.Fatal("restart accepted a failed transaction")
	}
	if !reflect.DeepEqual(f.values[a], original) || !localDNS(f.values[b]) {
		t.Fatalf("failed restart changed the preattempt settings: %#v", f.values)
	}
	f.values[a] = f.values[b]
	if err := d.command(ctx, "stop", l); err != nil || !reflect.DeepEqual(f.values[a], original) || f.values[b].Present {
		t.Fatalf("stop did not recover both journaled entries: %v, %#v", err, f.values)
	}
}
