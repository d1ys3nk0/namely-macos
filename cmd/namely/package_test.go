package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

type fakePackageLaunch struct {
	loaded       bool
	boot         func() error
	ready        func() error
	beforeUnload func()
	unload       func() error
}

func (f *fakePackageLaunch) loadedJob() (bool, error) { return f.loaded, nil }
func (f *fakePackageLaunch) bootstrap(string) error {
	if f.boot != nil {
		if err := f.boot(); err != nil {
			return err
		}
	}
	f.loaded = true
	return nil
}
func (f *fakePackageLaunch) bootout() error {
	if f.beforeUnload != nil {
		f.beforeUnload()
	}
	if f.unload != nil {
		if err := f.unload(); err != nil {
			return err
		}
	}
	f.loaded = false
	return nil
}
func (f *fakePackageLaunch) waitReady(context.Context) error {
	if f.ready != nil {
		return f.ready()
	}
	return nil
}

func TestPackageFreshInstall(t *testing.T) {
	for _, hasConfig := range []bool{false, true} {
		name := "without YAML"
		if hasConfig {
			name = "with YAML"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			service := &fakePackageLaunch{}
			p := testMacPackage(t, root, service)
			bin := writePackageFixture(t, root, "candidate", "candidate binary")
			plist := writePackageFixture(t, root, "candidate.plist", "candidate plist")
			profile := filepath.Join(p.control.dir, "config.yml")
			const config = "version: 1\nresolver: https://192.0.2.1/dns-query\n"
			original := dnsSnapshot{{"loc", "ethernet"}: {Present: true, Servers: []string{"192.0.2.53"}}}
			dns := &fakeDNS{values: original}
			p.control.dns = &dnsOwner{dir: p.control.dir, prefs: dns}
			service.boot = func() error {
				code := runDaemon(context.Background(), p.control, io.Discard, io.Discard, time.Second, func(context.Context) int {
					t.Fatal("fresh daemon started serving")
					return 1
				})
				if code != 0 {
					t.Fatalf("disabled daemon exit %d", code)
				}
				return nil
			}
			if hasConfig {
				writePackageFixture(t, p.control.dir, "config.yml", config)
				if code := run(context.Background(), []string{"validate", "-config", profile}, io.Discard, os.Stderr); code != 0 {
					t.Fatalf("invalid fixture: validate returned %d", code)
				}
			}
			if err := p.install(context.Background(), bin, plist); err != nil {
				t.Fatal(err)
			}
			if !service.loaded {
				t.Fatal("job must be registered")
			}
			s, err := p.control.state()
			if err != nil || s.BootEnabled || s.RuntimeWanted || s.AutoDNS {
				t.Fatalf("fresh state = %+v, %v", s, err)
			}
			if !reflect.DeepEqual(dns.values, original) {
				t.Fatal("fresh install changed DNS")
			}
			dir, err := os.Stat(p.control.dir)
			if err != nil || dir.Mode().Perm() != 0700 {
				t.Fatalf("state dir = %v, %v", dir, err)
			}
			assertPackageFile(t, p.binary, "candidate binary", 0755)
			assertPackageFile(t, p.plist, "candidate plist", 0644)
			if hasConfig {
				assertPackageFile(t, profile, config, 0600)
			} else if _, err := os.Stat(profile); !os.IsNotExist(err) {
				t.Fatalf("profile unexpectedly created: %v", err)
			}
		})
	}
}

func testMacPackage(t *testing.T, root string, service packageLaunch) macPackage {
	t.Helper()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	p := newMacPackage(root, service, controller{boot: func() (string, error) { return "boot", nil }}, os.Geteuid(), os.Getegid())
	for _, dir := range []string{filepath.Dir(p.control.dir), filepath.Dir(p.plist)} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func writePackageFixture(t *testing.T, dir, name, data string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertPackageFile(t *testing.T, path, want string, mode os.FileMode) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || string(b) != want {
		t.Fatalf("%s = %q, %v", path, b, err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat := fi.Sys().(*syscall.Stat_t)
	if int(stat.Uid) != os.Geteuid() || int(stat.Gid) != os.Getegid() {
		t.Fatalf("%s ownership = %d:%d", path, stat.Uid, stat.Gid)
	}
	if fi.Mode().Perm() != mode {
		t.Fatalf("%s permissions = %o, want %o", path, fi.Mode().Perm(), mode)
	}
}

func TestPackageUninstallRestoresOwnedDNS(t *testing.T) {
	root := t.TempDir()
	service := &fakePackageLaunch{}
	p := testMacPackage(t, root, service)
	bin := writePackageFixture(t, root, "candidate", "binary")
	plist := writePackageFixture(t, root, "candidate.plist", "plist")
	profile := writePackageFixture(t, p.control.dir, "config.yml", "user config")
	vpnRule := writePackageFixture(t, filepath.Join(root, "etc", "resolver"), "vpn.test", "nameserver 192.0.2.53")
	vpnFile := writePackageFixture(t, filepath.Dir(p.plist), "com.example.vpn.plist", "vpn")
	extra := writePackageFixture(t, p.control.dir, "operator.txt", "keep")
	id := dnsServiceID{"loc", "ethernet"}
	before := dnsSnapshot{id: {Present: true, Servers: []string{"192.0.2.1"}}}
	dns := &fakeDNS{values: before}
	p.control.dns = &dnsOwner{dir: p.control.dir, prefs: dns}
	ctx := context.Background()
	if err := p.install(ctx, bin, plist); err != nil {
		t.Fatal(err)
	}
	seedPackageAnalytics(t, p.control)
	writePackageFixture(t, p.control.dir, "config.yml", "user config")
	if err := p.control.command(ctx, "start", &fakeLaunch{}); err != nil {
		t.Fatal(err)
	}
	dns.values[id] = dnsAddresses{Present: true, Servers: []string{"198.51.100.53"}}
	if err := p.uninstall(); err == nil || !service.loaded {
		t.Fatal("uninstall removed service before resolving DNS restoration")
	}
	assertPackageFile(t, p.binary, "binary", 0755)
	assertPackageFile(t, p.plist, "plist", 0644)
	if !reflect.DeepEqual(dns.values[id].Servers, []string{"198.51.100.53"}) {
		t.Fatal("uninstall overwrote changed DNS")
	}
	dns.values[id] = dnsAddresses{Present: true, Servers: []string{"127.0.0.1"}}
	service.beforeUnload = func() {
		if !reflect.DeepEqual(dns.values, before) {
			t.Fatal("service unloaded before DNS restoration")
		}
	}
	if err := p.uninstall(); err != nil {
		t.Fatal(err)
	}
	if service.loaded {
		t.Fatal("job still registered")
	}
	for _, path := range []string{p.binary, p.plist, filepath.Join(p.control.dir, "dns-journal.json"), filepath.Join(p.control.dir, "state.json")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s still present: %v", path, err)
		}
	}
	assertPackageFile(t, profile, "user config", 0600)
	assertPackageFile(t, vpnRule, "nameserver 192.0.2.53", 0600)
	assertPackageFile(t, vpnFile, "vpn", 0600)
	assertPackageFile(t, extra, "keep", 0600)
	assertPackageAnalyticsRetained(t, p.control)
}

func TestPackageUpgradeRestoresKnownGoodWhenReplacementFails(t *testing.T) {
	for _, tc := range []struct {
		name   string
		active bool
		fail   string
	}{
		{"active", true, ""},
		{"enabled but stopped", false, ""},
		{"bootstrap fails", true, "bootstrap"},
		{"readiness fails", true, "readiness"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			service := &fakePackageLaunch{}
			p := testMacPackage(t, root, service)
			if err := p.install(ctx, writePackageFixture(t, root, "old", "old binary"), writePackageFixture(t, root, "old.plist", "old plist")); err != nil {
				t.Fatal(err)
			}
			seedPackageAnalytics(t, p.control)
			config := writePackageFixture(t, p.control.dir, "config.yml", "keep")
			if err := p.control.update(func(s *daemonState) {
				s.BootEnabled, s.RuntimeWanted, s.AutoDNS = !tc.active, tc.active, tc.active
			}); err != nil {
				t.Fatal(err)
			}
			before, err := p.control.state()
			if err != nil {
				t.Fatal(err)
			}
			validate := func() error {
				b, err := os.ReadFile(p.binary)
				if err != nil {
					return err
				}
				if string(b) == "new binary" {
					return errors.New("injected candidate failure")
				}
				return nil
			}
			if tc.fail == "bootstrap" {
				service.boot = validate
			}
			if tc.fail == "readiness" {
				service.ready = validate
			}
			err = p.install(ctx, writePackageFixture(t, root, "new", "new binary"), writePackageFixture(t, root, "new.plist", "new plist"))
			want := "new"
			if tc.fail != "" {
				want = "old"
			}
			if (err == nil) != (tc.fail == "") {
				t.Fatalf("install = %v", err)
			}
			if !service.loaded {
				t.Fatal("service unregistered after upgrade")
			}
			assertPackageFile(t, p.binary, want+" binary", 0755)
			assertPackageFile(t, p.plist, want+" plist", 0644)
			assertPackageFile(t, config, "keep", 0600)
			after, err := p.control.state()
			if err != nil || before != after {
				t.Fatalf("state changed from %+v to %+v: %v", before, after, err)
			}
			assertPackageAnalyticsRetained(t, p.control)
		})
	}
}

func seedPackageAnalytics(t *testing.T, d controller) {
	t.Helper()
	writePackageFixture(t, d.dir, "config.yml", "version: 1\nresolver: 127.0.0.1\nnetworks: []\nroutes: []\n")
	if code := installedStats(context.Background(), d, &fakeLaunch{}, []string{"enable"}, io.Discard, os.Stderr); code != 0 {
		t.Fatalf("enable analytics: %d", code)
	}
	addr, stop := startAnalyticsFixture(t, d)
	sendAnalyticsFixtureQuery(t, addr)
	if result := stop(); result.code != 0 || result.diagnostics != "" {
		t.Fatalf("flush analytics fixture: %+v", result)
	}
}

func assertPackageAnalyticsRetained(t *testing.T, d controller) {
	t.Helper()
	var history strings.Builder
	ctx := context.Background()
	l := &fakeLaunch{}
	if code := installedStats(ctx, d, l, []string{"history", "--json"}, &history, os.Stderr); code != 0 || !strings.Contains(history.String(), "record.test") {
		t.Fatalf("analytics history lost: %d %s", code, history.String())
	}
	var status strings.Builder
	if code := installedStats(ctx, d, l, []string{"status", "--json"}, &status, os.Stderr); code != 0 || !strings.Contains(status.String(), `"desired_enabled":true`) {
		t.Fatalf("analytics preference lost: %d %s", code, status.String())
	}
}

func TestPackageRollbackChecksRegistrationAfterFailedBootout(t *testing.T) {
	for _, stillLoaded := range []bool{false, true} {
		name := "confirmed absent"
		if stillLoaded {
			name = "still loaded"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			service := &fakePackageLaunch{}
			p := testMacPackage(t, root, service)
			if err := p.install(ctx, writePackageFixture(t, root, "old", "old binary"), writePackageFixture(t, root, "old.plist", "old plist")); err != nil {
				t.Fatal(err)
			}
			if err := p.control.update(func(s *daemonState) { s.RuntimeWanted = true }); err != nil {
				t.Fatal(err)
			}
			attempted := false
			service.ready = func() error {
				if attempted {
					return nil
				}
				attempted = true
				return errors.New("candidate did not become ready")
			}
			service.unload = func() error {
				if !attempted {
					return nil
				}
				service.loaded = stillLoaded
				return errors.New("bootout returned an error")
			}
			if err := p.install(ctx, writePackageFixture(t, root, "new", "new binary"), writePackageFixture(t, root, "new.plist", "new plist")); err == nil {
				t.Fatal("expected failed install")
			}
			if !service.loaded {
				t.Fatal("no registered job after handling rollback")
			}
			want := "old"
			if stillLoaded {
				want = "new"
				paths, err := filepath.Glob(filepath.Join(filepath.Dir(p.binary), ".namely-backup-*", "namely"))
				if err != nil || len(paths) != 1 {
					t.Fatalf("backup files: %v, %v", paths, err)
				}
				assertPackageFile(t, paths[0], "old binary", 0755)
			}
			assertPackageFile(t, p.binary, want+" binary", 0755)
			assertPackageFile(t, p.plist, want+" plist", 0644)
		})
	}
}

func TestPackageRetriesLateUninstallAndReinstallsInactive(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	service := &fakePackageLaunch{}
	p := testMacPackage(t, root, service)
	p.control.dns = &dnsOwner{dir: p.control.dir, prefs: &fakeDNS{}}
	bin := writePackageFixture(t, root, "package-binary", "binary")
	plist := writePackageFixture(t, root, "package.plist", "plist")
	if err := p.install(ctx, bin, plist); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("cannot remove CLI")
	p.removeFile = func(path string) error {
		if path == p.binary {
			return injected
		}
		return os.Remove(path)
	}
	if err := p.uninstall(); !errors.Is(err, injected) {
		t.Fatalf("unexpected uninstall result: %v", err)
	}
	assertPackageFile(t, p.binary, "binary", 0755)
	if service.loaded {
		t.Fatal("job still registered")
	}
	if err := p.install(ctx, bin, plist); err == nil {
		t.Fatal("installation accepted an interrupted uninstall")
	}
	p.removeFile = os.Remove
	if err := p.uninstall(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p.binary); !os.IsNotExist(err) {
		t.Fatalf("CLI remains: %v", err)
	}
	if err := p.install(ctx, bin, plist); err != nil {
		t.Fatal(err)
	}
	s, err := p.control.state()
	if err != nil || s.RuntimeWanted || s.BootEnabled || s.AutoDNS {
		t.Fatalf("reinstall state: %+v %v", s, err)
	}
}
