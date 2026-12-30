//go:build darwin && cgo

package main

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"strings"
	"testing"
)

func TestInstalledAnalyticsDarwinACL(t *testing.T) {
	d := controller{dir: privateAnalyticsFixtureDir(t)}
	p := analyticsPaths{d.dir}
	l := &fakeLaunch{}
	call := func(args ...string) (int, string) {
		t.Helper()
		var errs bytes.Buffer
		code := installedStats(context.Background(), d, l, args, io.Discard, &errs)
		return code, errs.String()
	}
	setACL := func(path string, args ...string) {
		t.Helper()
		if out, err := exec.Command("/bin/chmod", append(args, path)...).CombinedOutput(); err != nil {
			t.Fatalf("set fixture ACL: %v %s", err, out)
		}
	}
	setACL(d.dir, "+a", "everyone deny delete")
	if code, errs := call("enable"); code != 0 {
		t.Fatalf("deny ACL blocked enable: %d %s", code, errs)
	}
	setACL(p.setting(), "+a", "everyone allow read,write")
	if code, errs := call("status"); code == 0 || !strings.Contains(errs, "access-granting ACL") {
		t.Fatalf("unsafe control file accepted: %d %s", code, errs)
	}
	if code, errs := call("disable"); code != 0 {
		t.Fatalf("atomic disable did not replace unsafe control file: %d %s", code, errs)
	}
	setACL(p.dir(), "+a", "everyone allow search,add_file")
	if code, errs := call("enable"); code == 0 || !strings.Contains(errs, "access-granting ACL") {
		t.Fatalf("unsafe analytics directory accepted: %d %s", code, errs)
	}
	setACL(p.dir(), "-N")
	setACL(d.dir, "-N")
}
