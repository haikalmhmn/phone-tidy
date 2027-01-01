package main

import (
	"archive/zip"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fake(t *testing.T) string {
	d := t.TempDir()
	p, _ := filepath.Abs("testdata/fakeadb")
	t.Setenv("PHONETIDY_ADB", p)
	t.Setenv("FAKE_DIR", d)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	loadList()
	dial = func(string, string, time.Duration) (net.Conn, error) { c, _ := net.Pipe(); return c, nil }
	t.Cleanup(func() { dial = net.DialTimeout })
	return d
}

func TestDevices(t *testing.T) {
	ds := parseDevices("* daemon started successfully\nList of devices attached\nABC123\tunauthorized usb:1-1\nadb-X-y (2)._adb-tls-connect._tcp device product:p model:Pixel_8 device:d\n192.168.1.5:5555   offline\n")
	if len(ds) != 3 || !ds[0].USB || ds[0].State != "unauthorized" || ds[1].USB || ds[1].Model != "Pixel 8" ||
		ds[1].Serial != "adb-X-y (2)._adb-tls-connect._tcp" || ds[2].USB || ds[2].State != "offline" {
		t.Fatalf("%+v", ds)
	}
}

func TestDF(t *testing.T) {
	if a, b := parseDF("Filesystem 1K-blocks Used Available Use% Mounted on\n/dev/x 1000 400 600 40% /data"); a != 1024000 || b != 614400 {
		t.Fatal(a, b)
	}
	if a, b := parseDF("Filesystem               Size     Used     Free   Blksize\n/data                   12.5G     3.5G     9.0G   4096"); a != 12.5*(1<<30) || b != 9<<30 {
		t.Fatal(a, b)
	}
	if a, _ := parseDF("df: permission denied"); a != 0 {
		t.Fatal(a)
	}
}

func TestReadPhoneOnlyReads(t *testing.T) {
	d := fake(t)
	p, err := readPhone("X")
	if err != nil {
		t.Fatal(err)
	}
	if p.Brand != "samsung" || p.SDK != 35 || p.Battery != 76 || p.Total == 0 || p.RAM == 0 || len(p.Apps) != 17 || p.Apps[0].Pkg != "com.whatsapp" || p.Apps[0].Bytes != 5200e6 {
		t.Fatalf("%+v", p)
	}
	log, _ := os.ReadFile(d + "/calls.log")
	for _, l := range strings.Split(strings.TrimSpace(string(log)), "\n") {
		c := strings.TrimPrefix(l, "-s X shell ")
		ok := false
		for _, a := range []string{"getprop ", "df -k /data", "cat /proc/meminfo", "dumpsys battery", "dumpsys diskstats", "am get-current-user", "pm list packages ", "settings get ", "cmd role get-role-holders ", "cmd package resolve-activity ", "dumpsys webviewupdate"} {
			ok = ok || strings.HasPrefix(c, a)
		}
		if !ok {
			t.Errorf("unexpected command on phone: %s", l)
		}
	}
}

func TestQRPairing(t *testing.T) {
	d := fake(t)
	a := newApp("h")
	a.qrName = "phonetidy-test"
	os.WriteFile(d+"/scan", []byte("phonetidy-test"), 0o600)
	os.WriteFile(d+"/pass", []byte("secret"), 0o600)
	a.waitQR("phonetidy-test", "secret")
	if a.qrState != "paired" {
		t.Fatal(a.qrState, a.qrError)
	}
	s, err := a.state()
	if err != nil || len(s.(state).Devices) != 1 || len(s.(state).Found) != 1 {
		t.Fatalf("%+v %v", s, err)
	}
	a.qrName = "phonetidy-test"
	a.waitQR("phonetidy-test", "wrong")
	if a.qrState != "failed" {
		t.Fatal(a.qrState)
	}
}

func TestSamePhoneShownOnce(t *testing.T) {
	d := fake(t)
	os.WriteFile(d+"/usb", nil, 0o600)
	os.WriteFile(d+"/connected", nil, 0o600)
	s, _ := newApp("h").state()
	if ds := s.(state).Devices; len(ds) != 1 || ds[0].USB {
		t.Fatalf("%+v", ds)
	}
}

func TestPairRejected(t *testing.T) {
	fake(t)
	if err := pair("192.168.1.20:37001", "000000"); err == nil || !strings.Contains(err.Error(), "Wrong password") {
		t.Fatal(err)
	}
	if err := connect("192.168.1.20:41234"); err == nil {
		t.Fatal("connect to an unpaired phone should fail")
	}
}

func TestServerRefusesOutsiders(t *testing.T) {
	fake(t)
	a := newApp("127.0.0.1:9")
	call := func(host, token string) int {
		r := httptest.NewRequest("POST", "http://"+host+"/api/state", strings.NewReader("{}"))
		r.Header.Set("X-Token", token)
		w := httptest.NewRecorder()
		a.routes().ServeHTTP(w, r)
		return w.Code
	}
	if c := call("evil.example", a.token); c != http.StatusForbidden {
		t.Fatal(c)
	}
	if c := call("127.0.0.1:9", "bad"); c != http.StatusForbidden {
		t.Fatal(c)
	}
	if c := call("127.0.0.1:9", a.token); c != 200 {
		t.Fatal(c)
	}
}

func TestUnzip(t *testing.T) {
	mk := func(names ...string) string {
		p := filepath.Join(t.TempDir(), "a.zip")
		f, _ := os.Create(p)
		z := zip.NewWriter(f)
		for _, n := range names {
			w, _ := z.Create(n)
			w.Write([]byte("x"))
		}
		z.Close()
		f.Close()
		return p
	}
	d := t.TempDir()
	for range 2 { // a second install replaces the first
		if err := unzipTools(mk("platform-tools/", "platform-tools/"+exe("adb"), "platform-tools/lib64/a.so"), d); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(d, "platform-tools", "lib64", "a.so")); err != nil {
		t.Fatal(err)
	}
	if unzipTools(mk("../evil", "platform-tools/"+exe("adb")), d) == nil {
		t.Fatal("path outside the folder accepted")
	}
}

func TestSlowADBTimesOut(t *testing.T) {
	p := filepath.Join(t.TempDir(), "adb")
	os.WriteFile(p, []byte("#!/bin/sh\nexec sleep 20\n"), 0o755)
	t.Setenv("PHONETIDY_ADB", p)
	start := time.Now()
	if _, err := adb(300*time.Millisecond, "devices"); err == nil || time.Since(start) > 4*time.Second {
		t.Fatal(err, time.Since(start))
	}
}
