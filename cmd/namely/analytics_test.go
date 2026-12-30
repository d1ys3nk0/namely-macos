package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInstalledAnalyticsControlsAreIndependentOfLaunchIntent(t *testing.T) {
	d := controller{dir: privateAnalyticsFixtureDir(t), boot: func() (string, error) { t.Fatal("analytics consulted boot state"); return "", nil }}
	l := &fakeLaunch{}
	var out, errs bytes.Buffer
	call := func(args ...string) string {
		t.Helper()
		out.Reset()
		errs.Reset()
		if code := installedStats(context.Background(), d, l, args, &out, &errs); code != 0 {
			t.Fatalf("stats %v: %d %s", args, code, &errs)
		}
		return out.String()
	}
	status := func() map[string]any {
		t.Helper()
		var r map[string]any
		if err := json.Unmarshal([]byte(call("status", "--json")), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	defaults := status()
	if defaults["desired_enabled"] != false || defaults["effective_enabled"] != false || defaults["pending"] != false {
		t.Fatalf("fresh stats status: %v", defaults)
	}
	if result := call("enable"); !strings.Contains(result, "next daemon start") {
		t.Fatalf("enable output: %q", result)
	}
	pending := status()
	if l.running || pending["desired_enabled"] != true || pending["effective_enabled"] != false || pending["pending"] != true {
		t.Fatalf("enable should wait for next start: %v", pending)
	}
	call("disable")
	if got := status(); got["desired_enabled"] != false || got["pending"] != false {
		t.Fatalf("disable did not cancel pending setting: %v", got)
	}
}

func privateAnalyticsFixtureDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

type analyticsLaunch struct {
	launchBoundary
	pidOverride int
}

func (l analyticsLaunch) runningPID() (int, error) { return l.pidOverride, nil }

type listenerResult struct {
	code        int
	diagnostics string
}

type listeningOutput chan string

func (w listeningOutput) Write(p []byte) (int, error) {
	w <- string(p)
	return len(p), nil
}

func startAnalyticsFixture(t *testing.T, d controller) (string, func() listenerResult) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	logs := make(listeningOutput, 4)
	done := make(chan listenerResult, 1)
	go func() {
		var errs bytes.Buffer
		code := serveInstalledDNS(ctx, d, "127.0.0.1:0", logs, &errs)
		done <- listenerResult{code, errs.String()}
	}()
	stop := func() listenerResult {
		cancel()
		select {
		case result := <-done:
			return result
		case <-time.After(5 * time.Second):
			t.Fatal("fixture listener did not stop")
			return listenerResult{}
		}
	}
	t.Cleanup(cancel)
	select {
	case record := <-logs:
		addr, ok := strings.CutPrefix(record, "listening ")
		if !ok {
			t.Fatalf("unexpected readiness line %q", record)
		}
		// The serving goroutine emits the line and then publishes readiness.
		deadline := time.Now().Add(time.Second)
		for !(systemLaunch{dir: d.dir}).ready(os.Getpid()) {
			if time.Now().After(deadline) {
				t.Fatal("listener never marked ready")
			}
			time.Sleep(time.Millisecond)
		}
		return strings.TrimSpace(addr), stop
	case result := <-done:
		t.Fatalf("fixture listener exited: %+v", result)
	case <-time.After(5 * time.Second):
		t.Fatal("fixture listener never became ready")
	}
	return "", nil
}

func sendAnalyticsFixtureQuery(t *testing.T, addr string) {
	t.Helper()
	conn, err := net.Dial("udp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	// Unsupported TXT is answered locally, without using host DNS.
	packet := []byte{0, 1, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 6, 'r', 'e', 'c', 'o', 'r', 'd', 4, 't', 'e', 's', 't', 0, 0, 16, 0, 1}
	if _, err := conn.Write(packet); err != nil {
		t.Fatal(err)
	}
	if n, err := conn.Read(packet); err != nil || n < 12 || packet[2]&0x80 == 0 {
		t.Fatalf("missing DNS reply: %d %v", n, err)
	}
}

func TestInstalledAnalyticsNextStartAndClear(t *testing.T) {
	dir := privateAnalyticsFixtureDir(t)
	d := controller{dir: dir}
	writePackageFixture(t, dir, "config.yml", "version: 1\nresolver: 127.0.0.1\nnetworks: []\nroutes: []\n")
	l := &analyticsLaunch{launchBoundary: &fakeLaunch{}}
	call := func(args ...string) string {
		t.Helper()
		var out, errs bytes.Buffer
		if code := installedStats(context.Background(), d, l, args, &out, &errs); code != 0 {
			t.Fatalf("stats %v: %d %s", args, code, &errs)
		}
		return out.String()
	}
	status := func(desired, effective, pending bool) {
		t.Helper()
		var report map[string]any
		if err := json.Unmarshal([]byte(call("status", "--json")), &report); err != nil {
			t.Fatal(err)
		}
		if report["desired_enabled"] != desired || report["effective_enabled"] != effective || report["pending"] != pending {
			t.Fatalf("unexpected status: %v", report)
		}
	}
	addr, stop := startAnalyticsFixture(t, d)
	l.pidOverride = os.Getpid()
	call("enable")
	status(true, false, true)
	sendAnalyticsFixtureQuery(t, addr)
	if _, err := os.Stat((analyticsPaths{dir}).store()); !os.IsNotExist(err) {
		t.Fatalf("analytics was initialized before restart: %v", err)
	}
	if result := stop(); result.code != 0 || result.diagnostics != "" {
		t.Fatalf("stop: %+v", result)
	}

	addr, stop = startAnalyticsFixture(t, d)
	sendAnalyticsFixtureQuery(t, addr)
	status(true, true, false)
	call("disable")
	status(false, true, true)
	if result := stop(); result.code != 0 || result.diagnostics != "" {
		t.Fatalf("stop: %+v", result)
	}
	addr, stop = startAnalyticsFixture(t, d)
	status(false, false, false)
	sendAnalyticsFixtureQuery(t, addr)
	if history := call("history", "--json"); strings.Count(history, "record.test") != 1 {
		t.Fatalf("disable lost history or counted later traffic: %s", history)
	}
	call("clear")
	if history := call("history", "--json"); strings.Contains(history, "record.test") {
		t.Fatalf("clear left retained DNS history: %s", history)
	}
	status(false, false, false)
	if result := stop(); result.code != 0 || result.diagnostics != "" {
		t.Fatalf("stop: %+v", result)
	}
	l.pidOverride = 0
	status(false, false, false)
}

func TestInstalledAnalyticsStorageFailureLeavesDNSReady(t *testing.T) {
	dir := privateAnalyticsFixtureDir(t)
	d := controller{dir: dir}
	p := analyticsPaths{dir}
	writePackageFixture(t, dir, "config.yml", "version: 1\nresolver: 127.0.0.1\nnetworks: []\nroutes: []\n")
	if err := p.set(true); err != nil {
		t.Fatal(err)
	}
	// An analytics store at a symlink is refused even when its target is private.
	if err := os.Symlink(dir, p.store()); err != nil {
		t.Fatal(err)
	}
	addr, stop := startAnalyticsFixture(t, d)
	sendAnalyticsFixtureQuery(t, addr)
	var out, errs bytes.Buffer
	l := &analyticsLaunch{launchBoundary: &fakeLaunch{}, pidOverride: os.Getpid()}
	code := installedStats(context.Background(), d, l, []string{"status", "--json"}, &out, &errs)
	if code == 0 || !strings.Contains(errs.String(), "unsafe") || !strings.Contains(out.String(), `"effective_enabled":true`) {
		t.Fatalf("expected enabled setting and unavailable storage: %d %s %s", code, &out, &errs)
	}
	if result := stop(); result.code != 0 || !strings.Contains(result.diagnostics, "analytics unavailable") {
		t.Fatalf("analytics error affected DNS: %+v", result)
	}
	// The same PID without its live readiness lock no longer identifies
	// a running instance's effective settings.
	out.Reset()
	errs.Reset()
	code = installedStats(context.Background(), d, l, []string{"status", "--json"}, &out, &errs)
	if code == 0 || !strings.Contains(errs.String(), "unsafe") || !strings.Contains(out.String(), `"effective_enabled":null`) {
		t.Fatalf("expected unknown effective setting and unavailable storage: %d %s %s", code, &out, &errs)
	}
}

func TestInstalledAnalyticsStatusReportsStoppedWriterWithReadableHistory(t *testing.T) {
	d := controller{dir: privateAnalyticsFixtureDir(t)}
	seedPackageAnalytics(t, d)
	marker, err := newReadiness(d.dir, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	defer marker.close()
	enabled := true
	marker.analytics = &enabled
	if err := marker.mark(); err != nil {
		t.Fatal(err)
	}
	l := &analyticsLaunch{launchBoundary: &fakeLaunch{}, pidOverride: os.Getpid()}
	for _, flags := range [][]string{{"status"}, {"status", "--json"}} {
		var out, errs bytes.Buffer
		code := installedStats(context.Background(), d, l, flags, &out, &errs)
		if code == 0 || !strings.Contains(errs.String(), "analytics writer unavailable") {
			t.Fatalf("stopped writer was hidden from %v: %d %s %s", flags, code, &out, &errs)
		}
		if flags[len(flags)-1] == "--json" && !strings.Contains(out.String(), `"committed_clients":1`) {
			t.Fatalf("previous coverage omitted from status: %s", &out)
		}
	}
}

func TestInstalledAnalyticsRejectsNonRootAndPreservesPortableCommands(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires an unprivileged process")
	}
	var errs bytes.Buffer
	if code := run(context.Background(), []string{"stats", "enable"}, io.Discard, &errs); code == 0 || !strings.Contains(errs.String(), "requires root") {
		t.Fatalf("unprivileged enable: %d %s", code, &errs)
	}
	errs.Reset()
	if code := run(context.Background(), []string{"stats", "status", "--stats-dir="}, io.Discard, &errs); code != 2 || !strings.Contains(errs.String(), "--stats-dir is required") {
		t.Fatalf("explicit portable path: %d %s", code, &errs)
	}
}
