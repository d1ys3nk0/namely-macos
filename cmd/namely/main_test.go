package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestVersionReportsPackageAndPinnedCore(t *testing.T) {
	var out, errout bytes.Buffer
	if code := run(context.Background(), []string{"version"}, &out, &errout); code != 0 {
		t.Fatalf("version failed: %s", errout.String())
	}
	for _, want := range []string{"executable development\n", "core v0.1.0-rc.1.0.20261230170732-9302b39d250c\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("version output %q lacks %q", out.String(), want)
		}
	}
}
