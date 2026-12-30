//go:build !darwin || !cgo

package main

import (
	"errors"
	"runtime"
)

func checkAnalyticsACL(string) error {
	if runtime.GOOS == "darwin" {
		return errors.New("installed analytics requires a native macOS build with ACL support")
	}
	return nil // Linux ACL grants are constrained by the group mode bits.
}
