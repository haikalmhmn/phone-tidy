package main

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestRealPairing pairs with Android's own pairing service inside an emulator, through forwarded ports.
func TestRealPairing(t *testing.T) {
	serial := os.Getenv("PHONETIDY_PAIR")
	if serial == "" {
		t.Skip("no emulator")
	}
	v, _ := adb(10*time.Second, "version")
	m, _ := adb(10*time.Second, "mdns", "check")
	s, err := adb(10*time.Second, "mdns", "services")
	t.Logf("%s\n%s\n%q %v", v, m, s, err)
	adb(20*time.Second, "-s", serial, "root")
	time.Sleep(4 * time.Second)
	sh := func(c string) string {
		o, err := shell(serial, c)
		t.Logf("$ %s\n%s %v", c, strings.TrimSpace(o), err)
		return o
	}
	sh("cmd wifi status")
	sh("settings put global development_settings_enabled 1")
	w := sh("dumpsys wifi | grep -o 'BSSID: [0-9a-f:]*' | head -1")
	if b := regexp.MustCompile(`([0-9a-f]{2}:){5}[0-9a-f]{2}`).FindString(w); b != "" {
		sh("service call adb 4 i32 1 s16 " + b) // allow wireless debugging on this network
	}
	sh("settings put global adb_wifi_enabled 1")
	time.Sleep(3 * time.Second)
	sh("getprop service.adb.tls.port")
	sh("service call adb 11")
	sh("service call adb 9 s16 phonetidy-ci s16 secret123456") // pair by QR: name, password
	time.Sleep(3 * time.Second)
	tls := strings.TrimSpace(sh("getprop service.adb.tls.port"))
	pairPort := func() string {
		t.Helper()
		out := sh("cat /proc/net/tcp6 | awk '$4==\"0A\"{print $2}'")
		for _, m := range regexp.MustCompile(`0{32}:([0-9A-F]{4})`).FindAllStringSubmatch(out, -1) {
			if n, _ := strconv.ParseInt(m[1], 16, 32); n > 20000 && strconv.Itoa(int(n)) != tls {
				return strconv.Itoa(int(n))
			}
		}
		t.Fatal("no pairing port")
		return ""
	}
	// The emulator's own port relay, because adb can't pair through a tunnel that adb itself carries.
	relay := func(here, there string) {
		out, err := adb(10*time.Second, "-s", serial, "emu", "redir", "add", "tcp:"+here+":"+there)
		t.Log("relay", here, there, strings.TrimSpace(out), err)
	}
	relay("47001", pairPort())
	relay("47002", tls)
	a := newApp("h")
	// Only the port search can finish this, as no announcements leave the emulator.
	if err := a.pairAndConnect("127.0.0.1:47001", "secret123456"); err != nil {
		t.Fatal(err)
	}
	o, _ := adb(10*time.Second, "devices", "-l")
	t.Log(o)
	ready := ""
	for _, d := range parseDevices(o) {
		if d.State == "device" && validAddr(d.Serial) {
			ready = d.Serial
		} else if d.State == "offline" {
			t.Error("left a dead connection behind")
		}
	}
	if p, err := readPhone(ready); err != nil || len(p.Apps) < 50 {
		t.Fatal(err)
	}
	sh("service call adb 9 s16 phonetidy-ci s16 secret123456")
	time.Sleep(2 * time.Second)
	relay("47003", pairPort())
	t.Log("wrong code says:", a.pairAndConnect("127.0.0.1:47003", "123456"))
	t.Log("box closed says:", a.pairAndConnect("127.0.0.1:47004", "123456"))
	t.Log(diagnose("127.0.0.1:47002"))
}
