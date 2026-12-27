//go:build !darwin || !cgo

package main

import "errors"

type unsupportedDNSPreferences struct{}

func newSystemDNSPreferences() dnsPreferences { return unsupportedDNSPreferences{} }
func (unsupportedDNSPreferences) Transaction(func(dnsSnapshot) (dnsSnapshot, error)) error {
	return errors.New("system DNS preferences require macOS with cgo")
}
