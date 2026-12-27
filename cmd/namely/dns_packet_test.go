package main

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

// packetRouter is an offline model of default and scoped resolver selection. It
// sends an uncached DNS query to each configured server until one answers.
// Addresses map to high-port loopback traps; it never consults host DNS.
type packetRouter struct {
	defaults  dnsAddresses
	scoped    map[string]string
	endpoints map[string]string
}

func (r packetRouter) query(name string) {
	servers := r.defaults.Servers
	if server, ok := r.scoped[name]; ok {
		servers = []string{server}
	}
	for _, server := range servers {
		c, err := net.DialTimeout("udp4", r.endpoints[server], time.Second)
		if err != nil {
			continue
		}
		// A valid DNS header and one A question for the synthetic name.
		p := []byte{0, 1, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0}
		for _, label := range strings.Split(name, ".") {
			p = append(p, byte(len(label)))
			p = append(p, label...)
		}
		p = append(p, 0, 0, 1, 0, 1)
		_, _ = c.Write(p)
		_ = c.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
		var b [512]byte
		_, err = c.Read(b[:])
		c.Close()
		if err == nil {
			return
		}
	}
}
func packetTrap(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}
func expectPacket(t *testing.T, c *net.UDPConn, want bool) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
	var b [512]byte
	n, _, err := c.ReadFromUDP(b[:])
	if want && (err != nil || n == 0) {
		t.Fatalf("expected query packet: %v", err)
	}
	if !want && err == nil {
		t.Fatalf("unexpected DNS packet: %d bytes", n)
	}
}
func TestOfflineDefaultAndScopedPacketRoutingAcrossFailures(t *testing.T) {
	local, alternate, scoped := packetTrap(t), packetTrap(t), packetTrap(t)
	id := dnsServiceID{"location", "physical"}
	prefs := &fakeDNS{values: dnsSnapshot{id: {Present: true, Servers: []string{"192.0.2.53"}}}}
	dir := t.TempDir()
	owner := dnsOwner{dir: dir, prefs: prefs}
	d := controller{dir: dir, boot: func() (string, error) { return "boot", nil }, dns: &owner}
	launch := &fakeLaunch{}
	router := packetRouter{scoped: map[string]string{"private.test": "198.51.100.53"}, endpoints: map[string]string{"127.0.0.1": local.LocalAddr().String(), "192.0.2.53": alternate.LocalAddr().String(), "198.51.100.53": scoped.LocalAddr().String()}}
	router.defaults = prefs.values[id]
	router.query("uncached.test")
	expectPacket(t, alternate, true) // Prove the alternate trap detects a configured fallback.
	if err := d.command(context.Background(), "start", launch); err != nil {
		t.Fatal(err)
	}
	check := func(stage string) {
		t.Helper()
		router.defaults = prefs.values[id]
		router.query("uncached.test")
		expectPacket(t, local, true)
		expectPacket(t, alternate, false)
		expectPacket(t, scoped, false)
		router.query("private.test")
		expectPacket(t, scoped, true)
		expectPacket(t, local, false)
		expectPacket(t, alternate, false)
		t.Log(stage)
	}
	check("ready")
	if err := d.command(context.Background(), "restart", launch); err != nil {
		t.Fatal(err)
	}
	check("restart")
	launch.running = false // daemon crash: local trap deliberately never answers
	check("crash")
}
