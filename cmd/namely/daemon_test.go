package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBootPolicyAndRuntimeAreIndependent(t *testing.T) {
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "boot-a", nil }}
	if err := d.update(func(s *daemonState) { s.BootEnabled = true }); err != nil {
		t.Fatal(err)
	}
	s, err := d.state()
	if err != nil {
		t.Fatal(err)
	}
	if !s.BootEnabled || s.RuntimeWanted {
		t.Fatalf("enable changed current state: %+v", s)
	}
	d.boot = func() (string, error) { return "boot-b", nil }
	s, err = d.state()
	if err != nil {
		t.Fatal(err)
	}
	if !s.BootEnabled || !s.RuntimeWanted {
		t.Fatalf("enabled boot did not start: %+v", s)
	}
	if err := d.update(func(s *daemonState) { s.BootEnabled = false }); err != nil {
		t.Fatal(err)
	}
	s, err = d.state()
	if err != nil || s.BootEnabled || !s.RuntimeWanted {
		t.Fatalf("disable changed current state: %+v %v", s, err)
	}
	d.boot = func() (string, error) { return "boot-c", nil }
	s, err = d.state()
	if err != nil || s.BootEnabled || s.RuntimeWanted {
		t.Fatalf("disabled boot did not stop: %+v %v", s, err)
	}
	_ = context.Background()
	_ = filepath.Separator
}

func TestCommandChangesIndependentStates(t *testing.T) {
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "one", nil }}
	fake := &fakeLaunch{}
	if err := d.command(context.Background(), "enable", fake); err != nil {
		t.Fatal(err)
	}
	if fake.running {
		t.Fatal("enable started service")
	}
	if err := d.command(context.Background(), "start", fake); err != nil {
		t.Fatal(err)
	}
	if !fake.running {
		t.Fatal("start did not run service")
	}
	if err := d.command(context.Background(), "disable", fake); err != nil {
		t.Fatal(err)
	}
	if !fake.running {
		t.Fatal("disable stopped service")
	}
	if err := d.command(context.Background(), "stop", fake); err != nil {
		t.Fatal(err)
	}
	if fake.running {
		t.Fatal("stop left service running")
	}
	s, err := d.state()
	if err != nil || s.BootEnabled || s.RuntimeWanted {
		t.Fatalf("unexpected state %+v %v", s, err)
	}
}

type fakeLaunch struct {
	running bool
	pid     int
}

func (f *fakeLaunch) runningPID() (int, error) {
	if f.running {
		if f.pid == 0 {
			f.pid = 42
		}
		return f.pid, nil
	}
	return 0, nil
}
func (f *fakeLaunch) kick() error        { f.running = true; return nil }
func (f *fakeLaunch) restart() error     { f.running = true; f.pid++; return nil }
func (f *fakeLaunch) stop() error        { f.running = false; return nil }
func (f *fakeLaunch) ready(pid int) bool { return f.running && pid == f.pid }

func TestInvalidStateDoesNotGetReset(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte(`{"bootSessionID":"one"}`), 0600); err != nil {
		t.Fatal(err)
	}
	d := controller{dir: dir, boot: func() (string, error) { return "one", nil }}
	if _, err := d.state(); err == nil {
		t.Fatal("incomplete state was accepted")
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != `{"bootSessionID":"one"}` {
		t.Fatalf("invalid state overwritten: %q %v", b, err)
	}
}

func TestBootMatrixAndFirstCommandLatchesPreviousPolicy(t *testing.T) {
	for _, bootEnabled := range []bool{false, true} {
		for _, running := range []bool{false, true} {
			d := controller{dir: t.TempDir(), boot: func() (string, error) { return "old", nil }}
			if err := d.update(func(s *daemonState) { s.BootEnabled = bootEnabled; s.RuntimeWanted = running }); err != nil {
				t.Fatal(err)
			}
			d.boot = func() (string, error) { return "new", nil }
			// The first command on a new boot must apply the old boot policy first.
			if err := d.update(func(s *daemonState) { s.BootEnabled = !bootEnabled }); err != nil {
				t.Fatal(err)
			}
			s, err := d.state()
			if err != nil || s.RuntimeWanted != bootEnabled || s.BootEnabled == bootEnabled {
				t.Fatalf("old boot=%t running=%t: %+v %v", bootEnabled, running, s, err)
			}
		}
	}
}

func TestInterruptedCommandsCanBeRetried(t *testing.T) {
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "one", nil }}
	f := &fakeLaunch{}
	if err := d.update(func(s *daemonState) { s.RuntimeWanted = true }); err != nil {
		t.Fatal(err)
	}
	if err := d.command(context.Background(), "start", f); err != nil || !f.running {
		t.Fatalf("retry start: %v", err)
	}
	if err := d.update(func(s *daemonState) { s.RuntimeWanted = false }); err != nil {
		t.Fatal(err)
	}
	if err := d.command(context.Background(), "stop", f); err != nil || f.running {
		t.Fatalf("retry stop: %v", err)
	}
}

func TestGateStopsCleanlyOrReportsConfigurationFailure(t *testing.T) {
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "one", nil }}
	var out, errs bytes.Buffer
	if got := daemonMain(context.Background(), d, &out, &errs); got != 0 {
		t.Fatalf("stopped gate: %d %s", got, errs.String())
	}
	if err := d.update(func(s *daemonState) { s.RuntimeWanted = true }); err != nil {
		t.Fatal(err)
	}
	if got := daemonMain(context.Background(), d, &out, &errs); got == 0 {
		t.Fatal("missing configuration must fail for launchd recovery")
	}
}

type failedLaunch struct {
	fakeLaunch
	failure error
}

func (f *failedLaunch) kick() error { return f.failure }

func TestLaunchFailureLeavesIntentForRetry(t *testing.T) {
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "one", nil }}
	f := &failedLaunch{failure: errors.New("synthetic launchctl permission failure")}
	if err := d.command(context.Background(), "start", f); err == nil || !strings.Contains(err.Error(), "permission") {
		t.Fatalf("expected actionable failure: %v", err)
	}
	s, err := d.state()
	if err != nil || !s.RuntimeWanted {
		t.Fatalf("intent lost after failed start: %+v %v", s, err)
	}
	if err := d.command(context.Background(), "start", &f.fakeLaunch); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func TestDisabledBootDoesNotStopCrashRecoveryWithinCurrentBoot(t *testing.T) {
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "one", nil }}
	f := &fakeLaunch{}
	for _, cmd := range []string{"enable", "start", "disable"} {
		if err := d.command(context.Background(), cmd, f); err != nil {
			t.Fatal(err)
		}
	}
	f.running = false // Simulate a crash and launchd's retry entering the gate.
	s, err := d.state()
	if err != nil || s.BootEnabled || !s.RuntimeWanted {
		t.Fatalf("crash lost current intent: %+v %v", s, err)
	}
	if err := d.command(context.Background(), "start", f); err != nil {
		t.Fatal(err)
	}
	if err := d.command(context.Background(), "restart", f); err != nil {
		t.Fatal(err)
	}
}
