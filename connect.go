package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"strings"
	"syscall"
	"time"
)

var dial = net.DialTimeout // replaced in tests

// reach explains in plain words why a phone can't be reached, before adb gives a vague answer.
func reach(addr, pairing string) error {
	c, err := dial("tcp", addr, 5*time.Second)
	if err == nil {
		c.Close()
		return nil
	}
	if errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(err.Error(), "refused") {
		if pairing != "" {
			return errText("Step 1 worked: this computer can reach the phone. But nothing is waiting at that port. Keep the phone's pairing box open, and copy the address from inside that box. It's different from the one on the main Wireless debugging screen, and changes each time.")
		}
		return errText("This computer can reach the phone, but that port is closed. Copy the address from the main Wireless debugging screen. The number after the colon changes each time it is turned on.")
	}
	why := "This computer can't reach the phone at " + hostOf(addr) + ". "
	if near(addr) {
		return errText(why + "They look like they are on the same network, so the router is probably keeping devices apart. Avoid guest Wi-Fi, turn off “AP isolation” or “client isolation” on the router, and turn off any VPN on both. Sharing the computer's own hotspot with the phone also works.")
	}
	return errText(why + "They are on different networks: this computer is at " + strings.Join(myAddrs(), ", ") + ". Put both on the same Wi-Fi, and turn off any VPN.")
}

func near(addr string) bool {
	ip := net.ParseIP(hostOf(addr))
	for _, a := range adapters() {
		if ip != nil && a.Net.Contains(ip) {
			return true
		}
	}
	return false
}

func myAddrs() []string {
	res := []string{}
	for _, a := range adapters() {
		res = append(res, a.Net.IP.String())
	}
	if len(res) == 0 {
		res = append(res, "no network")
	}
	return res
}

// pairAndConnect does the whole job and says which half failed.
func (a *app) pairAndConnect(addr, secret string) error {
	if err := reach(addr, "pairing"); err != nil {
		return err
	}
	if err := pair(addr, secret); err != nil {
		return errText("This computer reached the phone, but pairing was refused. Close the pairing box on the phone, open it again and use the new code. (" + err.Error() + ")")
	}
	return a.connectAfterPair(addr)
}

// connectAfterPair finishes the job when adb doesn't connect by itself. The connection uses another port than
// pairing did: first listen for it, then look for it on the phone.
func (a *app) connectAfterPair(pairAddr string) error {
	host := hostOf(pairAddr)
	before := time.Now()
	for time.Since(before) < 8*time.Second {
		for _, s := range discover() {
			if s.Kind != "connect" || hostOf(s.Addr) != host {
				continue
			}
			dev, _ := adb(10*time.Second, "devices", "-l")
			if connected(a.dedupe(parseDevices(dev)), s) || connect(s.Addr) == nil {
				return nil
			}
		}
	}
	if scanPorts(host, func(addr string) bool { return addr != pairAddr && a.works(addr) }) {
		return nil
	}
	return errText("Pairing worked, but the phone's connection port could not be found. On the phone's main Wireless debugging screen, read “IP address & Port” and type it under “Connect by address”.")
}

// works connects to a port found by searching. adb also says "connected" to ports that belong to something
// else, so only a phone that is ready counts.
func (a *app) works(addr string) bool {
	if connect(addr) != nil {
		return false
	}
	for range 8 {
		if a.known(addr) == nil {
			return true
		}
		time.Sleep(400 * time.Millisecond)
	}
	adb(5*time.Second, "disconnect", addr)
	return false
}

// diagnose writes a report the person can read or send on.
func diagnose(phone string) string {
	var b strings.Builder
	p := func(f string, v ...any) { fmt.Fprintf(&b, f+"\n", v...) }
	p("Phone Tidy %s on %s", version, runtime.GOOS)
	out, err := adb(10*time.Second, "version")
	p("adb: %s", strings.ReplaceAll(strings.TrimSpace(out), "\n", " | "))
	if err != nil {
		p("adb problem: %v", err)
	}
	out, err = adb(10*time.Second, "mdns", "check")
	p("adb search: %s %v", strings.TrimSpace(out), errOr(err))
	as := adapters()
	p("This computer is on %d network(s):", len(as))
	for _, x := range as {
		p("  %s: %s", x.Name, x.Net)
	}
	out, err = adb(5*time.Second, "mdns", "services")
	list := func(who string, ss []Service) {
		p("%s found %d phone signal(s)", who, len(ss))
		for _, s := range ss {
			r := "reachable"
			if c, err := net.DialTimeout("tcp", s.Addr, 3*time.Second); err != nil {
				r = "not reachable: " + err.Error()
			} else {
				c.Close()
			}
			p("  %s at %s, %s", s.Kind, s.Addr, r)
		}
	}
	list("adb", parseMDNS(out))
	if err != nil {
		p("  problem: %v", err)
	}
	list("Phone Tidy", askWiFi(2500*time.Millisecond))
	if phone != "" {
		p("Phone address %s, same network: %v", phone, near(phone))
		if err := reach(phone, ""); err != nil {
			p("  %v", err)
		} else {
			p("  reachable")
		}
		if runtime.GOOS == "windows" {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if ping(ctx, hostOf(phone)) {
				p("  the phone answers a ping")
			} else {
				p("  the phone does not answer a ping")
			}
		}
	}
	return b.String()
}

func errOr(err error) string {
	if err == nil {
		return ""
	}
	return "(" + err.Error() + ")"
}
