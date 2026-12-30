package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/d1ys3nk0/namely-core/cli"
)

const daemonLabel = "org.namely.daemon"
const daemonDir = "/Library/Application Support/Namely"

type daemonState struct {
	BootEnabled   bool   `json:"bootEnabled"`
	BootSessionID string `json:"bootSessionID"`
	RuntimeWanted bool   `json:"runtimeWanted"`
	AutoDNS       bool   `json:"autoDNS"`
}
type controller struct {
	dir     string
	boot    func() (string, error)
	syncDir func(string) error
	dns     *dnsOwner
}

func bootSession() (string, error) {
	b, err := exec.Command("/usr/sbin/sysctl", "-n", "kern.bootsessionuuid").Output()
	if err != nil {
		return "", fmt.Errorf("read boot session: %w", err)
	}
	id := strings.TrimSpace(string(b))
	if id == "" {
		return "", errors.New("empty boot session ID")
	}
	return id, nil
}
func (d controller) locked(name string, fn func() error) error {
	if err := os.MkdirAll(d.dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(d.dir, name)
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		f, err = os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0600)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return fn()
}
func (d controller) tryCommandLock(fn func() error) error {
	f, err := os.OpenFile(filepath.Join(d.dir, "command.lock"), os.O_CREATE|os.O_RDONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
		return nil
	}
	if err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return fn()
}
func (d controller) update(change func(*daemonState)) error { return d.transact(change, false) }
func (d controller) syncStateDir() error {
	if d.syncDir != nil {
		return d.syncDir(d.dir)
	}
	dir, err := os.Open(d.dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
func (d controller) transact(change func(*daemonState), readOnly bool) error {
	return d.locked("state.lock", func() error {
		boot, err := d.boot()
		if err != nil {
			return err
		}
		s := daemonState{}
		data, err := os.ReadFile(filepath.Join(d.dir, "state.json"))
		if err == nil {
			var raw struct {
				BootEnabled   *bool   `json:"bootEnabled"`
				BootSessionID *string `json:"bootSessionID"`
				RuntimeWanted *bool   `json:"runtimeWanted"`
				AutoDNS       *bool   `json:"autoDNS"`
			}
			if err = json.Unmarshal(data, &raw); err != nil {
				return fmt.Errorf("invalid daemon state: %w", err)
			}
			if raw.BootEnabled == nil || raw.BootSessionID == nil || *raw.BootSessionID == "" || raw.RuntimeWanted == nil {
				return errors.New("invalid daemon state: missing required fields")
			}
			s = daemonState{BootEnabled: *raw.BootEnabled, BootSessionID: *raw.BootSessionID, RuntimeWanted: *raw.RuntimeWanted}
			if raw.AutoDNS != nil {
				s.AutoDNS = *raw.AutoDNS
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		before := s
		existed := err == nil
		if s.BootSessionID != boot {
			s.RuntimeWanted = s.BootEnabled
			s.AutoDNS = s.BootEnabled
			s.BootSessionID = boot
		}
		if change != nil {
			change(&s)
		}
		if existed && s == before {
			if !readOnly {
				if err = d.syncStateDir(); err != nil {
					return fmt.Errorf("state visible but durability uncertain; retry: %w", err)
				}
			}
			return nil
		}
		data, err = json.Marshal(s)
		if err != nil {
			return err
		}
		f, err := os.CreateTemp(d.dir, ".state-")
		if err != nil {
			return err
		}
		name := f.Name()
		defer os.Remove(name)
		if err = f.Chmod(0600); err == nil {
			_, err = f.Write(data)
		}
		if err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		if err = os.Rename(name, filepath.Join(d.dir, "state.json")); err != nil {
			return err
		}
		if err = d.syncStateDir(); err != nil {
			return fmt.Errorf("state visible but durability uncertain; retry: %w", err)
		}
		return nil
	})
}
func (d controller) state() (s daemonState, err error) {
	err = d.transact(func(v *daemonState) { s = *v }, true)
	return
}

type launchBoundary interface {
	runningPID() (int, error)
	kick() error
	restart() error
	stop() error
	ready(int) bool
}

func (d controller) command(ctx context.Context, name string, l launchBoundary) error {
	return d.locked("command.lock", func() error {
		switch name {
		case "enable":
			return d.update(func(s *daemonState) { s.BootEnabled = true })
		case "disable":
			return d.update(func(s *daemonState) { s.BootEnabled = false })
		case "start", "restart", "stop":
			want := name != "stop"
			if !want && d.dns != nil {
				// Keep the listener up until all owned entries are restored.
				if err := d.update(func(s *daemonState) { s.AutoDNS = false }); err != nil {
					return err
				}
				if err := d.dns.restore(); err != nil {
					return fmt.Errorf("restore DNS: %w", err)
				}
			}
			if err := d.update(func(s *daemonState) { s.RuntimeWanted = want; s.AutoDNS = false }); err != nil {
				return err
			}
			pid, err := l.runningPID()
			if err != nil {
				return err
			}
			if !want && pid != 0 {
				if err = l.stop(); err != nil {
					return err
				}
				deadline := time.NewTimer(5 * time.Second)
				defer deadline.Stop()
				tick := time.NewTicker(50 * time.Millisecond)
				defer tick.Stop()
				for pid != 0 {
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-deadline.C:
						return errors.New("service did not stop; retry stop and inspect launchd logs")
					case <-tick.C:
					}
					pid, err = l.runningPID()
					if err != nil {
						return err
					}
				}
			}
			if !want {
				return nil
			}
			oldPID := 0
			if name == "restart" && pid != 0 {
				oldPID = pid
				if err = l.restart(); err != nil {
					return err
				}
				pid = -1
			}
			kicked := false
			if pid == 0 {
				kicked = true
				if err = l.kick(); err != nil {
					return err
				}
			}
			deadline := time.NewTimer(5 * time.Second)
			defer deadline.Stop()
			tick := time.NewTicker(50 * time.Millisecond)
			defer tick.Stop()
			for {
				pid, err = l.runningPID()
				if err != nil {
					return err
				}
				if pid == 0 && !kicked && oldPID == 0 {
					if err = l.kick(); err != nil {
						return err
					}
					kicked = true
				}
				if pid != 0 && pid != oldPID && l.ready(pid) {
					if d.dns != nil {
						return d.dns.acquireAndActivate(func() error {
							err := d.update(func(s *daemonState) { s.AutoDNS = true })
							if err != nil {
								if fenceErr := d.update(func(s *daemonState) { s.AutoDNS = false }); fenceErr != nil {
									return errors.Join(err, fmt.Errorf("disable DNS reconciliation: %w", fenceErr))
								}
							}
							return err
						})
					}
					return nil
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-deadline.C:
					return errors.New("service did not become ready; inspect launchd logs for configuration or port errors")
				case <-tick.C:
				}
			}
		default:
			return fmt.Errorf("unknown daemon operation %q", name)
		}
	})
}

type systemLaunch struct{ dir string }

func launch(args ...string) ([]byte, error) {
	b, err := exec.Command("/bin/launchctl", args...).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("launchctl %s: %w: %s (check root privileges and daemon registration)", strings.Join(args, " "), err, strings.TrimSpace(string(b)))
	}
	return b, nil
}

var errLaunchAbsent = errors.New("Namely launch job is not registered")
var launchPID = regexp.MustCompile(`(?m)^\s*pid = ([0-9]+)\s*$`)

func (l systemLaunch) runningPID() (int, error) {
	b, err := launch("print", "system/"+daemonLabel)
	if err != nil {
		var status *exec.ExitError
		if errors.As(err, &status) && status.ExitCode() == 113 {
			return 0, fmt.Errorf("%w: %w", errLaunchAbsent, err)
		}
		return 0, err
	}
	m := launchPID.FindSubmatch(b)
	if len(m) == 0 {
		return 0, nil
	}
	return strconv.Atoi(string(m[1]))
}
func (l systemLaunch) kick() error { _, err := launch("kickstart", "system/"+daemonLabel); return err }
func (l systemLaunch) restart() error {
	_, err := launch("kickstart", "-k", "system/"+daemonLabel)
	return err
}
func (l systemLaunch) stop() error {
	_, err := launch("kill", "SIGTERM", "system/"+daemonLabel)
	return err
}

type readinessRecord struct {
	PID       int    `json:"pid"`
	Lock      string `json:"lock"`
	Analytics *bool  `json:"analytics,omitempty"`
}
type readiness struct {
	dir       string
	file      *os.File
	pid       int
	analytics *bool
}

func newReadiness(dir string, pid int) (*readiness, error) {
	paths, _ := filepath.Glob(filepath.Join(dir, ".ready-lock-*"))
	for _, path := range paths {
		f, e := os.Open(path)
		if e != nil {
			continue
		}
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			os.Remove(path)
			syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		}
		f.Close()
	}
	f, err := os.CreateTemp(dir, ".ready-lock-")
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	return &readiness{dir: dir, file: f, pid: pid}, nil
}
func (r *readiness) close() { name := r.file.Name(); r.file.Close(); os.Remove(name) }
func (r *readiness) mark() error {
	data, err := json.Marshal(readinessRecord{r.pid, filepath.Base(r.file.Name()), r.analytics})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(r.dir, ".ready-marker-")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(name, filepath.Join(r.dir, "ready"))
}
func (l systemLaunch) ready(pid int) bool {
	_, ready := l.readiness(pid)
	return ready
}
func (l systemLaunch) readiness(pid int) (readinessRecord, bool) {
	b, err := os.ReadFile(filepath.Join(l.dir, "ready"))
	if err != nil {
		return readinessRecord{}, false
	}
	var record readinessRecord
	if json.Unmarshal(b, &record) != nil || record.PID != pid || !strings.HasPrefix(record.Lock, ".ready-lock-") || filepath.Base(record.Lock) != record.Lock {
		return readinessRecord{}, false
	}
	f, err := os.Open(filepath.Join(l.dir, record.Lock))
	if err != nil {
		return readinessRecord{}, false
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err == nil {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return readinessRecord{}, false
	}
	return record, errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
}

type readyWriter struct {
	out    io.Writer
	ready  *readiness
	errout io.Writer
}

func (w readyWriter) Write(p []byte) (int, error) {
	n, err := w.out.Write(p)
	if strings.HasPrefix(string(p), "listening ") {
		if e := w.ready.mark(); e != nil {
			fmt.Fprintf(w.errout, "write readiness marker: %v\n", e)
		}
	}
	return n, err
}
func runDaemon(ctx context.Context, d controller, out, errout io.Writer, interval time.Duration, serve func(context.Context) int) int {
	s, err := d.state()
	if err != nil {
		fmt.Fprintf(errout, "daemon state: %v\n", err)
		return 1
	}
	if !s.RuntimeWanted {
		if d.dns != nil {
			if err := d.dns.restore(); err != nil {
				fmt.Fprintf(errout, "restore DNS: %v\n", err)
				return 1
			}
		}
		return 0
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	observerDone := make(chan struct{})
	defer func() { close(done); <-observerDone }()
	observeErr := make(chan error, 1)
	go func() {
		defer close(observerDone)
		timer := time.NewTicker(interval)
		defer timer.Stop()
		for {
			select {
			case <-done:
				return
			case <-runCtx.Done():
				return
			case <-timer.C:
				current, err := d.state()
				if err != nil {
					observeErr <- err
					cancel()
					return
				}
				if !current.RuntimeWanted {
					cancel()
					return
				}
				if d.dns != nil && current.AutoDNS {
					err = d.tryCommandLock(func() error {
						state, err := d.state()
						if err != nil {
							return err
						}
						if !state.RuntimeWanted || !state.AutoDNS {
							return nil
						}
						if !(systemLaunch{dir: d.dir}).ready(os.Getpid()) {
							return nil
						}
						return d.dns.acquire()
					})
					if err != nil {
						fmt.Fprintf(errout, "DNS reconciliation: %v\n", err)
					}
				}
			}
		}
	}()
	code := serve(runCtx)
	select {
	case err := <-observeErr:
		fmt.Fprintf(errout, "cannot observe daemon state: %v\n", err)
		return 1
	default:
	}
	if code == 0 {
		s, err = d.state()
		if err != nil || s.RuntimeWanted {
			fmt.Fprintln(errout, "service stopped unexpectedly; launchd will retry")
			return 1
		}
	}
	return code
}
func serveWithReadiness(ctx context.Context, d controller, out, errout io.Writer, enabled *bool, serve func(context.Context, io.Writer) int) int {
	r, err := newReadiness(d.dir, os.Getpid())
	if err != nil {
		fmt.Fprintf(errout, "readiness unavailable: %v; service continues unready\n", err)
		return serve(ctx, out)
	}
	defer r.close()
	r.analytics = enabled
	return serve(ctx, readyWriter{out, r, errout})
}
func daemonMain(ctx context.Context, d controller, out, errout io.Writer) int {
	if d.dns == nil && d.dir == daemonDir {
		d.dns = &dnsOwner{dir: d.dir, prefs: newSystemDNSPreferences()}
	}
	return runDaemon(ctx, d, out, errout, time.Second, func(ctx context.Context) int {
		return serveInstalledDNS(ctx, d, "127.0.0.1:53", out, errout)
	})
}
func serveInstalledDNS(ctx context.Context, d controller, listen string, out, errout io.Writer) int {
	p := analyticsPaths{d.dir}
	enabled, err := p.desired()
	if err != nil {
		fmt.Fprintln(errout, "analytics unavailable:", err)
	}
	args := []string{"serve", "-config", filepath.Join(d.dir, "config.yml"), "-listen", listen}
	if enabled {
		args = append(args, "--stats-dir", p.store())
	}
	return serveWithReadiness(ctx, d, out, errout, &enabled, func(ctx context.Context, w io.Writer) int {
		return cli.RunProcess(ctx, args, w, errout, version)
	})
}
func daemonControl(ctx context.Context, args []string, out, errout io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(errout, "usage: namely <start|stop|restart|enable|disable|status>")
		return 2
	}
	if os.Geteuid() != 0 {
		fmt.Fprintln(errout, "daemon control requires root; retry with sudo")
		return 1
	}
	d := controller{dir: daemonDir, boot: bootSession}
	d.dns = &dnsOwner{dir: d.dir, prefs: newSystemDNSPreferences()}
	l := systemLaunch{dir: daemonDir}
	if args[0] == "status" {
		s, err := d.state()
		if err != nil {
			fmt.Fprintln(errout, err)
			return 1
		}
		pid, err := l.runningPID()
		if err != nil {
			fmt.Fprintln(errout, err)
			return 1
		}
		fmt.Fprintf(out, "boot enabled: %t\nruntime wanted: %t\nrunning: %t\nready: %t\n", s.BootEnabled, s.RuntimeWanted, pid != 0, pid != 0 && l.ready(pid))
		if (pid != 0) != s.RuntimeWanted || (pid != 0 && !l.ready(pid)) {
			fmt.Fprintln(errout, "service state differs from intent or is not ready; retry start or stop and inspect /var/log/namely.log")
			return 1
		}
		return 0
	}
	if err := d.command(ctx, args[0], l); err != nil {
		fmt.Fprintf(errout, "%s: %v; retry and inspect /var/log/namely.log\n", args[0], err)
		return 1
	}
	return 0
}
