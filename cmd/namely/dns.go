package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
)

type dnsServiceID struct {
	Location string
	Service  string
}
type dnsAddresses struct {
	Present bool
	Servers []string
}
type dnsSnapshot map[dnsServiceID]dnsAddresses
type dnsPreferences interface {
	Transaction(func(dnsSnapshot) (dnsSnapshot, error)) error
}
type dnsEntry struct {
	ID     dnsServiceID
	Before dnsAddresses
}
type dnsJournal struct{ Entries []dnsEntry }
type dnsOwner struct {
	dir   string
	prefs dnsPreferences
}

func (o dnsOwner) journal() (dnsJournal, error) {
	var j dnsJournal
	b, err := os.ReadFile(filepath.Join(o.dir, "dns-journal.json"))
	if os.IsNotExist(err) {
		return j, nil
	}
	if err != nil {
		return j, err
	}
	if err = json.Unmarshal(b, &j); err != nil {
		return j, fmt.Errorf("invalid DNS journal: %w", err)
	}
	if len(j.Entries) == 0 {
		return j, errors.New("invalid empty DNS journal")
	}
	seen := map[dnsServiceID]bool{}
	for _, e := range j.Entries {
		if e.ID.Location == "" || e.ID.Service == "" || seen[e.ID] {
			return j, errors.New("invalid DNS journal entry")
		}
		seen[e.ID] = true
	}
	return j, nil
}
func (o dnsOwner) save(j dnsJournal) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(o.dir, ".dns-journal-")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(name, filepath.Join(o.dir, "dns-journal.json")); err != nil {
		return err
	}
	return syncDNSDir(o.dir)
}
func syncDNSDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
func loopback(a dnsAddresses) bool {
	for _, s := range a.Servers {
		ip := net.ParseIP(s)
		if ip != nil && ip.IsLoopback() {
			return true
		}
	}
	return false
}
func localDNS(a dnsAddresses) bool {
	return a.Present && reflect.DeepEqual(a.Servers, []string{"127.0.0.1"})
}
func cloneDNS(s dnsSnapshot) dnsSnapshot {
	n := dnsSnapshot{}
	for k, v := range s {
		v.Servers = append([]string(nil), v.Servers...)
		n[k] = v
	}
	return n
}
func (o dnsOwner) acquire() error { return o.acquireAndActivate(nil) }

// An explicit start commits ownership only after the reconciliation intent is
// persisted. Roll back changed settings while keeping prior journal entries.
func (o dnsOwner) acquireAndActivate(activate func() error) error {
	return (controller{dir: o.dir}).locked("dns.lock", func() error {
		j, err := o.journal()
		if err != nil {
			return err
		}
		prior := len(j.Entries)
		var reacquired map[dnsServiceID]bool
		err = o.prefs.Transaction(func(current dnsSnapshot) (dnsSnapshot, error) {
			known := map[dnsServiceID]dnsAddresses{}
			for _, e := range j.Entries {
				known[e.ID] = e.Before
			}
			next := cloneDNS(current)
			changed := false
			reacquiring := map[dnsServiceID]bool{}
			for id, v := range current {
				before, owned := known[id]
				if owned {
					if !localDNS(v) {
						if !reflect.DeepEqual(v, before) {
							return nil, fmt.Errorf("DNS for %v changed by another owner", id)
						}
						reacquiring[id] = true
					}
				} else {
					if loopback(v) {
						return nil, fmt.Errorf("unowned loopback DNS for %v", id)
					}
					j.Entries = append(j.Entries, dnsEntry{id, v})
					changed = true
				}
				next[id] = dnsAddresses{Present: true, Servers: []string{"127.0.0.1"}}
			}
			if len(current) == 0 {
				return nil, errors.New("no eligible DNS services")
			}
			if changed {
				if err := o.save(j); err != nil {
					return nil, fmt.Errorf("persist DNS journal: %w", err)
				}
			} else if err := syncDNSDir(o.dir); err != nil {
				return nil, err
			}
			reacquired = reacquiring
			return next, nil
		})
		if activate == nil {
			return err
		}
		if err == nil {
			err = activate()
		}
		if err != nil {
			if rollbackErr := o.restoreEntries(prior, reacquired); rollbackErr != nil {
				return errors.Join(err, fmt.Errorf("DNS rollback incomplete: %w", rollbackErr))
			}
		}
		return err
	})
}
func (o dnsOwner) restore() error {
	return (controller{dir: o.dir}).locked("dns.lock", func() error {
		return o.restoreEntries(0, nil)
	})
}

// restoreEntries runs under dns.lock. It retains the first keep journal entries
// and restores their settings only if this attempt reacquired them.
func (o dnsOwner) restoreEntries(keep int, reacquired map[dnsServiceID]bool) error {
	j, err := o.journal()
	if err != nil {
		return err
	}
	if len(j.Entries) < keep {
		return errors.New("prior DNS journal entries missing")
	}
	if len(j.Entries) == keep && len(reacquired) == 0 {
		return syncDNSDir(o.dir)
	}
	pending := dnsJournal{Entries: append([]dnsEntry(nil), j.Entries[:keep]...)}
	incomplete := false
	err = o.prefs.Transaction(func(current dnsSnapshot) (dnsSnapshot, error) {
		next := cloneDNS(current)
		for i, e := range j.Entries {
			retain := i < keep
			if retain && !reacquired[e.ID] {
				continue
			}
			v, ok := current[e.ID]
			switch {
			case ok && localDNS(v):
				next[e.ID] = e.Before
			case !ok || !reflect.DeepEqual(v, e.Before):
				incomplete = true
				if !retain {
					pending.Entries = append(pending.Entries, e)
				}
			}
		}
		return next, nil
	})
	if err != nil {
		return err
	}
	switch {
	case len(pending.Entries) == 0:
		if err = os.Remove(filepath.Join(o.dir, "dns-journal.json")); err == nil {
			err = syncDNSDir(o.dir)
		}
	case len(pending.Entries) < len(j.Entries):
		err = o.save(pending)
	}
	if err != nil {
		return fmt.Errorf("persist DNS restoration progress: %w", err)
	}
	if incomplete {
		return errors.New("DNS restoration incomplete: service missing or changed by another owner")
	}
	return nil
}
