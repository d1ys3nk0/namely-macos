package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"

	"github.com/d1ys3nk0/namely-core/cli"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

type exitingLaunch struct {
	calls  int
	kicked bool
}

func (f *exitingLaunch) runningPID() (int, error) {
	f.calls++
	if f.kicked {
		return 12, nil
	}
	if f.calls == 1 {
		return 11, nil
	}
	return 0, nil
}
func (f *exitingLaunch) kick() error        { f.kicked = true; return nil }
func (f *exitingLaunch) restart() error     { return nil }
func (f *exitingLaunch) stop() error        { return nil }
func (f *exitingLaunch) ready(pid int) bool { return f.kicked && pid == 12 }
func TestStartKicksAfterStoppedGateExits(t *testing.T) {
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "one", nil }}
	f := &exitingLaunch{}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := d.command(ctx, "start", f); err != nil {
		t.Fatalf("start did not reconcile exiting gate: %v", err)
	}
}

func TestReadingUnchangedStateDoesNotReplaceFile(t *testing.T) {
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "one", nil }}
	if _, err := d.state(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(d.dir, "state.json")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.state(); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("read replaced unchanged state")
	}
}

func TestPostRenameSyncFailureReportsVisibleIntentAndRetry(t *testing.T) {
	fail := false
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "one", nil }, syncDir: func(string) error {
		if fail {
			return errors.New("synthetic sync failure")
		}
		return nil
	}}
	if _, err := d.state(); err != nil {
		t.Fatal(err)
	}
	fail = true
	err := d.update(func(s *daemonState) { s.RuntimeWanted = true })
	if err == nil || !strings.Contains(err.Error(), "durability") {
		t.Fatalf("expected durability warning: %v", err)
	}
	s, err := d.state()
	if err != nil || !s.RuntimeWanted {
		t.Fatalf("new intent not visible: %+v %v", s, err)
	}
	if err = d.update(func(s *daemonState) { s.RuntimeWanted = true }); err == nil {
		t.Fatal("retry must reattempt durability sync")
	}
	fail = false
	if err = d.update(func(s *daemonState) { s.RuntimeWanted = true }); err != nil {
		t.Fatalf("retry sync: %v", err)
	}
}

func TestDaemonObservesStopWhenControllerIsInterrupted(t *testing.T) {
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "one", nil }}
	if err := d.update(func(s *daemonState) { s.RuntimeWanted = true }); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	done := make(chan int, 1)
	go func() {
		done <- runDaemon(context.Background(), d, io.Discard, io.Discard, 10*time.Millisecond, func(ctx context.Context) int { close(started); <-ctx.Done(); return 0 })
	}()
	<-started
	if err := d.update(func(s *daemonState) { s.RuntimeWanted = false }); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("intentional stop returned %d", code)
		}
	case <-time.After(time.Second):
		t.Fatal("daemon ignored persisted stop")
	}
}

func TestStaleReadinessDoesNotSurviveInvocation(t *testing.T) {
	dir := t.TempDir()
	l := systemLaunch{dir: dir}
	r, err := newReadiness(dir, 42)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.mark(); err != nil {
		t.Fatal(err)
	}
	if !l.ready(42) {
		t.Fatal("live invocation should be ready")
	}
	r.close()
	if l.ready(42) {
		t.Fatal("stale marker accepted after invocation ended and PID reused")
	}
}

func TestDaemonReportsMalformedProfileAndBusyPort(t *testing.T) {
	d := controller{dir: t.TempDir(), boot: func() (string, error) { return "one", nil }}
	if err := d.update(func(s *daemonState) { s.RuntimeWanted = true }); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(d.dir, "config.yml")
	if err := os.WriteFile(config, []byte("version: [bad\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var output, errs bytes.Buffer
	serve := func(addr string) int {
		return runDaemon(context.Background(), d, &output, &errs, time.Second, func(ctx context.Context) int {
			return cli.Run(ctx, []string{"serve", "-config", config, "-listen", addr}, &output, &errs, version)
		})
	}
	if code := serve("127.0.0.1:0"); code == 0 || errs.Len() == 0 {
		t.Fatalf("malformed profile code=%d error=%q", code, errs.String())
	}
	if err := os.WriteFile(config, []byte("version: 1\nresolver: 127.0.0.1\nnetworks: []\nroutes: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	socket, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	errs.Reset()
	if code := serve(socket.LocalAddr().String()); code == 0 || !strings.Contains(errs.String(), "address already in use") {
		t.Fatalf("busy port code=%d error=%q", code, errs.String())
	}
}

func TestStatusReadsExistingStateWhenStorageIsReadOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file permissions")
	}
	dir := t.TempDir()
	d := controller{dir: dir, boot: func() (string, error) { return "one", nil }}
	if _, err := d.state(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "state.lock"), 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if _, err := d.state(); err != nil {
		t.Fatalf("read-only status failed: %v", err)
	}
}

func TestReadinessCreationFailureStillStartsService(t *testing.T) {
	dir := t.TempDir()
	d := controller{dir: dir, boot: func() (string, error) { return "one", nil }}
	if err := d.update(func(s *daemonState) { s.RuntimeWanted = true }); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	var errs bytes.Buffer
	called := false
	code := serveWithReadiness(context.Background(), d, io.Discard, &errs, nil, func(context.Context, io.Writer) int { called = true; return 1 })
	if !called || code != 1 || !strings.Contains(errs.String(), "readiness") {
		t.Fatalf("service not started or failure hidden: %t %d %q", called, code, errs.String())
	}
}
func TestStaleReadinessLocksAreReclaimed(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 8; i++ {
		r, err := newReadiness(dir, 42)
		if err != nil {
			t.Fatal(err)
		}
		r.file.Close()
	}
	r, err := newReadiness(dir, 43)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	files, err := filepath.Glob(filepath.Join(dir, ".ready-lock-*"))
	if err != nil || len(files) != 1 {
		t.Fatalf("stale locks: %v %v", files, err)
	}
}
