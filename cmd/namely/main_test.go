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
	for _, want := range []string{"executable development", "core v0.0.0-20261227172638-1303a3437823"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("version output %q lacks %q", out.String(), want)
		}
	}
}
