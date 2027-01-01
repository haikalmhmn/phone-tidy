package main

import (
	"os"
	"regexp"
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
	ports := sh("cat /proc/net/tcp6 /proc/net/tcp | awk '$4==\"0A\"{print $2}'")
	tls := strings.TrimSpace(sh("getprop service.adb.tls.port"))
	sh("logcat -d | grep -iE 'adbwifi|AdbDebugging|adbd' | tail -25")
	t.Log("listening", ports, "tls", tls)
	found := ""
	for _, h := range regexp.MustCompile(`:([0-9A-F]{4})\b`).FindAllStringSubmatch(ports, -1) {
		var n int
		for _, c := range h[1] {
			n = n*16 + strings.IndexRune("0123456789ABCDEF", c)
		}
		if n < 30000 || itoa(n) == tls {
			continue
		}
		if _, err := adb(10*time.Second, "-s", serial, "forward", "tcp:47001", "tcp:"+itoa(n)); err != nil {
			continue
		}
		if err := pair("127.0.0.1:47001", "wrong"); err != nil {
			t.Log("wrong password says:", err)
		}
		sh("service call adb 9 s16 phonetidy-ci s16 secret123456")
		time.Sleep(time.Second)
		if err := pair("127.0.0.1:47001", "secret123456"); err == nil {
			found = itoa(n)
			break
		} else {
			t.Log(n, err)
		}
	}
	if found == "" {
		t.Fatal("pairing did not work")
	}
	if _, err := adb(10*time.Second, "-s", serial, "forward", "tcp:47002", "tcp:"+tls); err != nil {
		t.Fatal(err)
	}
	a := newApp("h")
	a.hw["x"] = "x"
	// Only the port search can find it here, as no announcements cross into the emulator.
	if err := a.connectAfterPair("127.0.0.1:47001"); err != nil {
		t.Fatal(err)
	}
	o, _ := adb(10*time.Second, "devices", "-l")
	t.Log(o)
	if err := a.known("127.0.0.1:47002"); err != nil {
		t.Fatal(err)
	}
}

func itoa(n int) string {
	s := ""
	for ; n > 0; n /= 10 {
		s = string(rune('0'+n%10)) + s
	}
	return s
}
