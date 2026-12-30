package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/d1ys3nk0/namely-core/cli"
)

type analyticsPaths struct{ stateDir string }

func (p analyticsPaths) dir() string     { return filepath.Join(p.stateDir, "analytics") }
func (p analyticsPaths) store() string   { return filepath.Join(p.dir(), "history") }
func (p analyticsPaths) setting() string { return filepath.Join(p.dir(), "collection") }

func privateAnalyticsPath(path string, dir bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat := info.Sys().(*syscall.Stat_t)
	valid := info.IsDir() && info.Mode().Perm() == 0700
	if !dir {
		valid = info.Mode().IsRegular() && info.Mode().Perm() == 0600 && stat.Nlink == 1
	}
	if !valid || int(stat.Uid) != os.Geteuid() {
		return fmt.Errorf("unsafe analytics ownership, mode or file type: %s", path)
	}
	return checkAnalyticsACL(path)
}

func (p analyticsPaths) checkStateDir() error {
	// The installed parent is system-owned. Check ancestors before accessing
	// state so a writable parent or ACL cannot redirect the control path.
	for dir := filepath.Dir(p.stateDir); dir != "."; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		uid := int(info.Sys().(*syscall.Stat_t).Uid)
		if !info.IsDir() || uid != 0 && uid != os.Geteuid() || info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return fmt.Errorf("unsafe analytics ancestor: %s", dir)
		}
		if err := checkAnalyticsACL(dir); err != nil {
			return err
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	return privateAnalyticsPath(p.stateDir, true)
}

func (p analyticsPaths) desired() (bool, error) {
	if err := p.checkStateDir(); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if err := privateAnalyticsPath(p.dir(), true); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if err := privateAnalyticsPath(p.setting(), false); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	data, err := os.ReadFile(p.setting())
	if err != nil {
		return false, err
	}
	switch string(data) {
	case "enabled\n":
		return true, nil
	case "disabled\n":
		return false, nil
	default:
		return false, fmt.Errorf("invalid analytics setting at %s; use stats enable or disable to replace it", p.setting())
	}
}

func (p analyticsPaths) set(enabled bool) error {
	// The installer creates the protected state directory.
	if err := p.checkStateDir(); err != nil {
		return err
	}
	if err := os.Mkdir(p.dir(), 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := privateAnalyticsPath(p.dir(), true); err != nil {
		return err
	}
	value := "disabled\n"
	if enabled {
		value = "enabled\n"
	}
	f, err := os.CreateTemp(p.dir(), ".collection-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = privateAnalyticsPath(f.Name(), false); err == nil {
		_, err = io.WriteString(f, value)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), p.setting()); err != nil {
		return err
	}
	// Persist the setting and, if this is first use, its containing directory.
	for _, dir := range []string{p.dir(), p.stateDir} {
		if err := (controller{dir: dir}).syncStateDir(); err != nil {
			return fmt.Errorf("analytics setting visible but durability uncertain; retry: %w", err)
		}
	}
	return nil
}

func portableStatsArgs(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		flag := strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-")
		if strings.HasPrefix(arg, "-") && (flag == "stats-dir" || strings.HasPrefix(flag, "stats-dir=")) {
			return true
		}
	}
	return false
}

func installedStats(ctx context.Context, d controller, l launchBoundary, args []string, out, errout io.Writer) int {
	p := analyticsPaths{d.dir}
	if len(args) > 0 {
		switch args[0] {
		case "enable", "disable":
			if len(args) != 1 {
				fmt.Fprintf(errout, "usage: namely stats %s\n", args[0])
				return 2
			}
			if err := p.set(args[0] == "enable"); err != nil {
				fmt.Fprintln(errout, "analytics setting:", err)
				return 1
			}
			fmt.Fprintf(out, "analytics set to %sd for the next daemon start; run namely restart to apply it to a running service\n", args[0])
			return 0
		case "status":
			return installedStatsStatus(ctx, p, l, args[1:], out, errout)
		}
	}
	// Insert the path before the Core flags, after any command and domain name.
	n := 0
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		n++
	}
	if n == 1 && args[0] == "domain" && len(args) > 1 && !strings.HasPrefix(args[1], "-") {
		n++
	}
	portable := append([]string{"stats"}, args[:n]...)
	portable = append(portable, "--stats-dir", p.store())
	return cli.RunProcess(ctx, append(portable, args[n:]...), out, errout, version)
}

func installedStatsStatus(ctx context.Context, p analyticsPaths, l launchBoundary, args []string, out, errout io.Writer) int {
	fs := flag.NewFlagSet("stats status", flag.ContinueOnError)
	fs.SetOutput(errout)
	asJSON := fs.Bool("json", false, "show output as JSON")
	if fs.Parse(args) != nil || fs.NArg() != 0 {
		return 2
	}
	var desired, effective, pending *bool
	code := 0
	want, err := p.desired()
	if err == nil {
		desired = &want
	} else {
		fmt.Fprintln(errout, "analytics setting:", err)
		code = 1
	}
	pid, err := l.runningPID()
	switch {
	case errors.Is(err, errLaunchAbsent) || err == nil && pid == 0:
		off := false
		effective = &off
	case err != nil:
		fmt.Fprintln(errout, "analytics daemon status:", err)
		code = 1
	default:
		if record, ready := (systemLaunch{dir: p.stateDir}).readiness(pid); ready {
			effective = record.Analytics
		}
	}
	if desired != nil && effective != nil {
		differs := *desired != *effective
		pending = &differs
	}
	coreArgs := []string{"stats", "status", "--stats-dir", p.store()}
	var coreOutput bytes.Buffer
	if *asJSON {
		coreArgs = append(coreArgs, "--json")
	} else {
		fmt.Fprintf(out, "desired %s\neffective %s\npending %s\n", analyticsSetting(desired), analyticsSetting(effective), analyticsPending(pending))
		if pending != nil && *pending {
			fmt.Fprintln(out, "analytics change applies at the next daemon start")
		}
	}
	coreStatus := map[string]any{"schema_version": 1}
	if _, err := os.Lstat(p.store()); errors.Is(err, os.ErrNotExist) {
		state := "not initialized"
		if effective != nil && *effective {
			state = "unavailable"
			fmt.Fprintln(errout, "analytics writer unavailable; inspect /var/log/namely.log")
			code = 1
		}
		coreStatus["state"] = state
		if !*asJSON {
			fmt.Fprintln(out, "writer", state)
		}
	} else {
		if status := cli.RunProcess(ctx, coreArgs, &coreOutput, errout, version); status != 0 {
			code = status
		}
		var healthy bool
		if *asJSON && coreOutput.Len() > 0 {
			decoder := json.NewDecoder(&coreOutput)
			decoder.UseNumber()
			if err := decoder.Decode(&coreStatus); err != nil {
				fmt.Fprintln(errout, "analytics status JSON:", err)
				return 1
			}
			held, _ := coreStatus["writer_lock_held"].(bool)
			healthy = held && (coreStatus["state"] == "active" || coreStatus["state"] == "degraded")
		} else if !*asJSON {
			// Core reports an offline active or degraded sample as stale.
			// Keep the health decision and displayed report on one snapshot.
			firstLine, _, _ := strings.Cut(coreOutput.String(), "\n")
			healthy = firstLine == "writer active" || firstLine == "writer degraded"
			if _, err := coreOutput.WriteTo(out); err != nil {
				fmt.Fprintln(errout, "write analytics status:", err)
				return 1
			}
		}
		if effective != nil && *effective && !healthy {
			fmt.Fprintln(errout, "analytics writer unavailable or unresponsive; inspect /var/log/namely.log")
			code = 1
		}
	}
	if *asJSON {
		coreStatus["desired_enabled"], coreStatus["effective_enabled"], coreStatus["pending"] = desired, effective, pending
		if err := json.NewEncoder(out).Encode(coreStatus); err != nil {
			fmt.Fprintln(errout, "write analytics status:", err)
			return 1
		}
	}
	return code
}

func analyticsSetting(value *bool) string {
	switch {
	case value == nil:
		return "unknown"
	case *value:
		return "enabled"
	default:
		return "disabled"
	}
}

func analyticsPending(value *bool) string {
	if value == nil {
		return "unknown"
	}
	return fmt.Sprint(*value)
}
