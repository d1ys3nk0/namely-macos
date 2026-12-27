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
}
type controller struct {
	dir  string
	boot func() (string, error)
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
	f, err := os.OpenFile(filepath.Join(d.dir, name), os.O_CREATE|os.O_RDWR, 0600)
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
func (d controller) update(change func(*daemonState)) error {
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
			}
			if err = json.Unmarshal(data, &raw); err != nil {
				return fmt.Errorf("invalid daemon state: %w", err)
			}
			if raw.BootEnabled == nil || raw.BootSessionID == nil || *raw.BootSessionID == "" || raw.RuntimeWanted == nil {
				return errors.New("invalid daemon state: missing required fields")
			}
			s = daemonState{*raw.BootEnabled, *raw.BootSessionID, *raw.RuntimeWanted}
		} else if !os.IsNotExist(err) {
			return err
		}
		if s.BootSessionID != boot {
			s.RuntimeWanted = s.BootEnabled
			s.BootSessionID = boot
		}
		if change != nil {
			change(&s)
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
		dir, err := os.Open(d.dir)
		if err != nil {
			return err
		}
		defer dir.Close()
		return dir.Sync()
	})
}
func (d controller) state() (s daemonState, err error) {
	err = d.update(func(v *daemonState) { s = *v })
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
			if err := d.update(func(s *daemonState) { s.RuntimeWanted = want }); err != nil {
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
			if pid == 0 {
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
				if pid != 0 && pid != oldPID && l.ready(pid) {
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

var launchPID = regexp.MustCompile(`(?m)^\s*pid = ([0-9]+)\s*$`)

func (l systemLaunch) runningPID() (int, error) {
	b, err := launch("print", "system/"+daemonLabel)
	if err != nil {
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
func (l systemLaunch) ready(pid int) bool {
	b, err := os.ReadFile(filepath.Join(l.dir, "ready"))
	return err == nil && string(b) == strconv.Itoa(pid)
}

type readyWriter struct {
	out io.Writer
	dir string
}

func (w readyWriter) Write(p []byte) (int, error) {
	n, err := w.out.Write(p)
	if strings.HasPrefix(string(p), "listening ") {
		if e := os.WriteFile(filepath.Join(w.dir, "ready"), []byte(strconv.Itoa(os.Getpid())), 0600); e != nil {
			fmt.Fprintf(os.Stderr, "write readiness marker: %v\n", e)
		}
	}
	return n, err
}
func daemonMain(ctx context.Context, d controller, out, errout io.Writer) int {
	s, err := d.state()
	if err != nil {
		fmt.Fprintf(errout, "daemon state: %v\n", err)
		return 1
	}
	if !s.RuntimeWanted {
		return 0
	}
	if err = os.Remove(filepath.Join(d.dir, "ready")); err != nil && !os.IsNotExist(err) {
		fmt.Fprintf(errout, "clear readiness: %v\n", err)
		return 1
	}
	code := cli.Run(ctx, []string{"serve", "-config", filepath.Join(d.dir, "config.yml"), "-listen", "127.0.0.1:53"}, readyWriter{out, d.dir}, errout, version)
	if code == 0 {
		s, err = d.state()
		if err != nil || s.RuntimeWanted {
			fmt.Fprintln(errout, "service stopped unexpectedly; launchd will retry")
			return 1
		}
	}
	return code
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
