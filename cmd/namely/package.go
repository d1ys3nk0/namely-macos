package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

type packageLaunch interface {
	loadedJob() (bool, error)
	bootstrap(string) error
	bootout() error
	waitReady(context.Context) error
}

type macPackage struct {
	binary, plist, marker string
	control               controller
	job                   packageLaunch
	uid, gid              int
	removeFile            func(string) error
}

func newMacPackage(root string, job packageLaunch, control controller, uid, gid int) macPackage {
	control.dir = filepath.Join(root, daemonDir)
	return macPackage{
		binary:  filepath.Join(root, "/Library/Namely/namely"),
		plist:   filepath.Join(root, "/Library/LaunchDaemons/"+daemonLabel+".plist"),
		marker:  filepath.Join(control.dir, "package.json"),
		control: control, job: job, uid: uid, gid: gid, removeFile: os.Remove,
	}
}

func (p macPackage) checkPath(path string, dir bool) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if int(fi.Sys().(*syscall.Stat_t).Uid) != p.uid || fi.Mode().Perm()&0022 != 0 ||
		(dir && !fi.IsDir()) || (!dir && !fi.Mode().IsRegular()) {
		return fmt.Errorf("unsafe ownership, access mode or file type: %s", path)
	}
	return nil
}

func (p macPackage) ensureDir(path string, mode fs.FileMode) error {
	if err := os.Mkdir(path, mode); err == nil {
		return os.Chown(path, p.uid, p.gid)
	} else if !errors.Is(err, fs.ErrExist) {
		return err
	}
	return p.checkPath(path, true)
}

func (p macPackage) prepare() error {
	if err := p.checkPath(filepath.Dir(filepath.Dir(p.plist)), true); err != nil {
		return err
	}
	for _, path := range []string{filepath.Dir(p.plist), filepath.Dir(p.control.dir), filepath.Dir(p.binary)} {
		if err := p.ensureDir(path, 0755); err != nil {
			return err
		}
	}
	if err := p.ensureDir(p.control.dir, 0700); err != nil {
		return err
	}
	// Validate files used by the daemon before the Installer runs it as root.
	for _, name := range []string{"config.yml", "command.lock", "state.lock", "dns.lock", "state.json", "dns-journal.json"} {
		if err := p.checkPath(filepath.Join(p.control.dir, name), false); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return os.Chmod(p.control.dir, 0700)
}

type packageRecord struct {
	Binary, Plist string
	Removing      bool `json:",omitempty"`
}

func (p macPackage) installed() (packageRecord, bool, error) {
	var record packageRecord
	if err := p.checkPath(p.marker, false); errors.Is(err, fs.ErrNotExist) {
		return record, false, nil
	} else if err != nil {
		return record, false, err
	}
	b, err := os.ReadFile(p.marker)
	if err != nil {
		return record, false, err
	}
	if err := json.Unmarshal(b, &record); err != nil {
		return record, false, fmt.Errorf("invalid package record: %w", err)
	}
	return record, true, nil
}

func packageHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func (p macPackage) verifyFile(path, digest string, missingOK bool) error {
	if err := p.checkPath(path, false); err != nil {
		if missingOK && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	actual, err := packageHash(path)
	if err != nil {
		return err
	}
	if digest == "" || digest != actual {
		return fmt.Errorf("file is not owned by this package: %s", path)
	}
	return nil
}

type packageFile struct {
	path, candidate, backup string
	swapped                 bool
}

func (p macPackage) stage(path string, data io.Reader, mode fs.FileMode, upgrade bool) (file packageFile, err error) {
	file.path = path
	f, err := os.CreateTemp(filepath.Dir(path), ".namely-stage-")
	if err != nil {
		return file, err
	}
	file.candidate = f.Name()
	defer func() {
		if err != nil {
			file.clean()
		}
	}()
	_, err = io.Copy(f, data)
	if err == nil {
		err = f.Chown(p.uid, p.gid)
	}
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil || !upgrade {
		return file, err
	}
	backupDir, err := os.MkdirTemp(filepath.Dir(path), ".namely-backup-")
	if err != nil {
		return file, err
	}
	file.backup = filepath.Join(backupDir, filepath.Base(path))
	err = os.Link(path, file.backup)
	return file, err
}

func (f packageFile) clean() {
	if f.candidate != "" {
		os.Remove(f.candidate)
	}
	if f.backup != "" {
		os.Remove(f.backup)
		os.Remove(filepath.Dir(f.backup))
	}
}

func (f packageFile) revert() error {
	if !f.swapped {
		return nil
	}
	if f.backup != "" {
		if err := os.Rename(f.backup, f.path); err != nil {
			return fmt.Errorf("restore %s from %s: %w", f.path, f.backup, err)
		}
		return nil
	}
	return os.Remove(f.path)
}

func (p macPackage) install(ctx context.Context, binary, plist string) error {
	if err := p.prepare(); err != nil {
		return err
	}
	return p.control.locked("command.lock", func() error {
		return p.installLocked(ctx, binary, plist)
	})
}

func (p macPackage) installLocked(ctx context.Context, binary, plist string) (result error) {
	old, recorded, err := p.installed()
	if err != nil {
		return err
	}
	if old.Removing {
		for _, path := range []string{p.binary, p.plist} {
			if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("finish the interrupted Namely uninstall before installing: %s", path)
			}
		}
	}
	upgrade := recorded && !old.Removing
	for path, digest := range map[string]string{p.binary: old.Binary, p.plist: old.Plist} {
		if err := p.verifyFile(path, digest, !upgrade); err != nil {
			return err
		}
	}
	loaded, err := p.job.loadedJob()
	if err != nil {
		return err
	}
	if !upgrade {
		if loaded {
			return errors.New("an unowned Namely launch job is already registered")
		}
		for _, name := range []string{"state.json", "dns-journal.json"} {
			if _, err := os.Lstat(filepath.Join(p.control.dir, name)); !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("resolve previous Namely state before installing: %s", name)
			}
		}
	}
	var state daemonState
	if upgrade {
		state, err = p.control.state()
		if err != nil {
			return err
		}
	}
	var files []packageFile
	var oldUnloaded, candidateLoaded bool
	defer func() {
		if result != nil {
			var rollback error
			if candidateLoaded {
				if unloadErr := p.job.bootout(); unloadErr != nil {
					loaded, inspectErr := p.job.loadedJob()
					if inspectErr != nil || loaded {
						// Keep the files and ownership record paired with the
						// candidate while it may still be registered.
						result = errors.Join(result, fmt.Errorf("package rollback incomplete; candidate may still be registered, prior files retained in .namely-backup-* directories: %w", errors.Join(unloadErr, inspectErr)))
						return
					}
				}
			}
			for i := len(files) - 1; i >= 0; i-- {
				rollback = errors.Join(rollback, files[i].revert())
			}
			if rollback == nil && oldUnloaded {
				rollback = p.job.bootstrap(p.plist)
				if rollback == nil && state.RuntimeWanted {
					rollback = p.job.waitReady(context.WithoutCancel(ctx))
				}
			}
			if !upgrade && candidateLoaded && rollback == nil {
				if removeErr := os.Remove(filepath.Join(p.control.dir, "state.json")); !errors.Is(removeErr, fs.ErrNotExist) {
					rollback = removeErr
				}
			}
			if rollback != nil {
				result = errors.Join(result, fmt.Errorf("package rollback incomplete; inspect launchd and the .namely-backup-* directories before retrying: %w", rollback))
				return
			}
		}
		for _, file := range files {
			file.clean()
		}
	}()

	var next packageRecord
	for _, spec := range []struct {
		src, dst string
		mode     fs.FileMode
		digest   *string
	}{
		{binary, p.binary, 0755, &next.Binary},
		{plist, p.plist, 0644, &next.Plist},
	} {
		f, err := os.Open(spec.src)
		if err != nil {
			return err
		}
		staged, err := p.stage(spec.dst, f, spec.mode, upgrade)
		f.Close()
		if err != nil {
			return err
		}
		files = append(files, staged)
		*spec.digest, err = packageHash(staged.candidate)
		if err != nil {
			return err
		}
	}
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	record, err := p.stage(p.marker, strings.NewReader(string(data)), 0600, recorded)
	if err != nil {
		return err
	}
	files = append(files, record)

	if loaded {
		if err := p.job.bootout(); err != nil {
			return err
		}
		oldUnloaded = true
	}
	for i := range files {
		if err := os.Rename(files[i].candidate, files[i].path); err != nil {
			return err
		}
		files[i].swapped = true
	}
	if err := p.job.bootstrap(p.plist); err != nil {
		return err
	}
	candidateLoaded = true
	if state.RuntimeWanted {
		return p.job.waitReady(ctx)
	}
	return nil
}

func (p macPackage) uninstall() error {
	if err := p.prepare(); err != nil {
		return err
	}
	return p.control.locked("command.lock", func() error {
		record, owned, err := p.installed()
		if err != nil {
			return err
		}
		if !owned {
			return errors.New("no Namely package ownership record")
		}
		for path, digest := range map[string]string{p.binary: record.Binary, p.plist: record.Plist} {
			if err := p.verifyFile(path, digest, true); err != nil {
				return err
			}
		}

		// Apply the same restoration fence as stop. Leave the listener
		// available and the uninstall retryable if restoration is incomplete.
		if err := p.control.update(func(s *daemonState) { s.AutoDNS = false }); err != nil {
			return err
		}
		if err := p.control.dns.restore(); err != nil {
			return fmt.Errorf("restore DNS before removal: %w", err)
		}
		if err := p.control.update(func(s *daemonState) {
			s.BootEnabled, s.RuntimeWanted = false, false
		}); err != nil {
			return err
		}
		loaded, err := p.job.loadedJob()
		if err != nil {
			return err
		}
		if loaded {
			if err := p.job.bootout(); err != nil {
				return err
			}
		}

		// Retain ownership through the final deletion, which removes the
		// uninstall entry point. A later install recognizes a completed
		// removal by this marker and the absence of both package files.
		record.Removing = true
		data, err := json.Marshal(record)
		if err != nil {
			return err
		}
		staged, err := p.stage(p.marker, strings.NewReader(string(data)), 0600, false)
		if err != nil {
			return err
		}
		defer staged.clean()
		if err := os.Rename(staged.candidate, p.marker); err != nil {
			return err
		}
		if err := p.control.syncStateDir(); err != nil {
			return err
		}
		for _, path := range []string{p.plist, filepath.Join(p.control.dir, "ready"), filepath.Join(p.control.dir, "state.json"), p.binary} {
			if err := p.removeFile(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("remove %s; retry uninstall: %w", path, err)
			}
		}
		return nil
	})
}

type installerLaunch struct{ systemLaunch }

func (l installerLaunch) loadedJob() (bool, error) {
	_, err := launch("print", "system/"+daemonLabel)
	if err == nil {
		return true, nil
	}
	// launchctl reports an absent service with bootstrap error 113.
	var status *exec.ExitError
	if errors.As(err, &status) && status.ExitCode() == 113 {
		return false, nil
	}
	return false, err
}

func (l installerLaunch) bootstrap(path string) error {
	_, err := launch("bootstrap", "system", path)
	return err
}

func (l installerLaunch) bootout() error {
	_, err := launch("bootout", "system/"+daemonLabel)
	return err
}

func (l installerLaunch) waitReady(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		pid, err := l.runningPID()
		if err != nil {
			return err
		}
		if pid != 0 && l.ready(pid) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("replacement service did not become ready: %w", ctx.Err())
		case <-tick.C:
		}
	}
}

func packageCommand(ctx context.Context, args []string, errout io.Writer) int {
	if runtime.GOOS != "darwin" || os.Geteuid() != 0 {
		fmt.Fprintln(errout, "package lifecycle requires macOS and root")
		return 1
	}
	d := controller{dir: daemonDir, boot: bootSession}
	p := newMacPackage("/", installerLaunch{systemLaunch{dir: daemonDir}}, d, 0, 0)
	var err error
	switch {
	case len(args) == 3 && args[0] == "_install-package":
		err = p.install(ctx, args[1], args[2])
	case len(args) == 1 && args[0] == "uninstall":
		p.control.dns = &dnsOwner{dir: p.control.dir, prefs: newSystemDNSPreferences()}
		err = p.uninstall()
	default:
		fmt.Fprintln(errout, "usage: namely uninstall")
		return 2
	}
	if err != nil {
		fmt.Fprintf(errout, "%s: %v\n", args[0], err)
		return 1
	}
	return 0
}
