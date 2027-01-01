package main

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Service is one phone that adb can see announcing itself on the Wi-Fi.
type Service struct {
	Name string `json:"name"`
	Kind string `json:"kind"` // "connect" or "pairing"
	Addr string `json:"addr"`
}

func parseMDNS(out string) []Service {
	res := []Service{}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 3 {
			continue
		}
		addr := f[len(f)-1]
		if !validAddr(addr) {
			continue
		}
		s := Service{Name: f[0], Addr: addr}
		switch {
		case strings.Contains(l, "_adb-tls-connect"):
			s.Kind = "connect"
		case strings.Contains(l, "_adb-tls-pairing"):
			s.Kind = "pairing"
		default:
			continue
		}
		res = append(res, s)
	}
	return res
}

// Device is one line of "adb devices -l".
type Device struct {
	Serial string `json:"serial"`
	State  string `json:"state"`
	Model  string `json:"model"`
	USB    bool   `json:"usb"`
	HW     string `json:"-"`
}

func parseDevices(out string) []Device {
	res := []Device{}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || strings.HasPrefix(l, "List of") || strings.HasPrefix(l, "*") {
			continue
		}
		// A serial can hold spaces ("adb-X (2)._adb-tls-connect._tcp"), so look for the state.
		i := -1
		for j := 1; j < len(f); j++ {
			switch f[j] {
			case "device", "offline", "unauthorized", "authorizing", "connecting", "recovery", "sideload", "bootloader", "no":
				i = j
			}
			if i > 0 {
				break
			}
		}
		if i < 0 {
			continue
		}
		idx := strings.Index(l, " "+f[i])
		if t := strings.Index(l, "\t"+f[i]); t >= 0 {
			idx = t
		}
		d := Device{Serial: strings.TrimSpace(l[:idx]), State: f[i]}
		if f[i] == "no" {
			d.State = "no permissions"
		}
		for _, x := range f[i:] {
			if v, ok := strings.CutPrefix(x, "model:"); ok {
				d.Model = strings.ReplaceAll(v, "_", " ")
			}
		}
		d.USB = !strings.Contains(d.Serial, "_adb-tls-connect") && !validAddr(d.Serial)
		res = append(res, d)
	}
	return res
}

var addrRe = regexp.MustCompile(`^(\d{1,3}(\.\d{1,3}){3}|\[[0-9a-fA-F:]+(%\w+)?\]):\d{1,5}$`)

func validAddr(s string) bool { return addrRe.MatchString(s) }

// parsePackages reads "pm list packages" output.
func parsePackages(out string) map[string]bool {
	m := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(strings.TrimSpace(l), "package:"); ok && p != "" {
			m[p] = true
		}
	}
	return m
}

// parseDF returns total and free bytes from the df output of new and old Android.
func parseDF(out string) (total, free int64) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 {
		return 0, 0
	}
	f := strings.Fields(strings.Join(lines[1:], " "))
	if len(f) < 4 {
		return 0, 0
	}
	if strings.Contains(lines[0], "1K-blocks") {
		return size(f[1]) * 1024, size(f[3]) * 1024
	}
	return size(f[1]), size(f[3]) // Android 6 and older: "/data 12.5G 3.1G 9.4G 4096"
}

func size(s string) int64 {
	mul := float64(1)
	if s != "" {
		switch s[len(s)-1] {
		case 'K':
			mul = 1 << 10
		case 'M':
			mul = 1 << 20
		case 'G':
			mul = 1 << 30
		case 'T':
			mul = 1 << 40
		}
		if mul > 1 {
			s = s[:len(s)-1]
		}
	}
	v, _ := strconv.ParseFloat(s, 64)
	return int64(v * mul)
}

// parseDiskstats returns bytes used per package (app + data + cache), from Android 8 on.
func parseDiskstats(out string) map[string]int64 {
	list := func(key string) []string {
		for _, l := range strings.Split(out, "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), key+": ["); ok {
				return strings.Split(strings.TrimSuffix(strings.TrimSpace(v), "]"), ",")
			}
		}
		return nil
	}
	names := list("Package Names")
	res := map[string]int64{}
	for _, k := range []string{"App Sizes", "App Data Sizes", "Cache Sizes"} {
		vals := list(k)
		if len(vals) != len(names) {
			continue
		}
		for i, n := range names {
			v, _ := strconv.ParseInt(strings.TrimSpace(vals[i]), 10, 64)
			if n = strings.Trim(strings.TrimSpace(n), `"`); n != "" && v > 0 {
				res[n] += v
			}
		}
	}
	return res
}

func field(out, key string) string {
	for _, l := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), key+":"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

var makers = []struct{ prefix, name string }{
	{"com.google.", "Google"}, {"com.android.", "Android"}, {"android", "Android"},
	{"com.samsung.", "Samsung"}, {"com.sec.", "Samsung"},
	{"com.miui.", "Xiaomi"}, {"com.xiaomi.", "Xiaomi"}, {"com.mi.", "Xiaomi"},
	{"com.huawei.", "Huawei"}, {"com.hihonor.", "Honor"},
	{"com.oppo.", "Oppo"}, {"com.coloros.", "Oppo"}, {"com.heytap.", "Oppo"}, {"com.realme.", "Realme"},
	{"com.oneplus.", "OnePlus"}, {"com.vivo.", "Vivo"}, {"com.bbk.", "Vivo"},
	{"com.motorola.", "Motorola"}, {"com.nothing.", "Nothing"}, {"com.transsion.", "Transsion"},
	{"com.sony", "Sony"}, {"com.asus.", "Asus"}, {"com.lge.", "LG"},
	{"com.facebook.", "Meta"}, {"com.microsoft.", "Microsoft"}, {"com.netflix.", "Netflix"},
	{"com.qualcomm.", "Qualcomm"}, {"com.qti.", "Qualcomm"}, {"com.mediatek.", "MediaTek"},
}

func maker(pkg string) string {
	for _, m := range makers {
		if pkg == m.prefix || strings.HasSuffix(m.prefix, ".") && strings.HasPrefix(pkg, m.prefix) ||
			m.prefix == "com.sony" && strings.HasPrefix(pkg, "com.sony") {
			return m.name
		}
	}
	return ""
}

// App is one app on the phone.
type App struct {
	Pkg      string   `json:"pkg"`
	Maker    string   `json:"maker"`
	System   bool     `json:"system"`
	State    string   `json:"state"` // on, off, removed
	Bytes    int64    `json:"bytes"`
	Level    string   `json:"level"`
	Desc     string   `json:"desc"`
	Why      string   `json:"why"`
	NeededBy []string `json:"neededBy"`
}

func buildApps(system, user, disabled, gone map[string]bool, sizes map[string]int64) []App {
	res := []App{}
	add := func(m map[string]bool, sys bool, state string) {
		for p := range m {
			if sys && user[p] {
				continue
			}
			a := App{Pkg: p, Maker: maker(p), System: sys, State: state, Bytes: sizes[p]}
			if disabled[p] && state == "on" {
				a.State = "off"
			}
			res = append(res, a)
		}
	}
	add(system, true, "on")
	add(user, false, "on")
	add(gone, true, "removed")
	sort.Slice(res, func(i, j int) bool {
		if res[i].Bytes != res[j].Bytes {
			return res[i].Bytes > res[j].Bytes
		}
		return res[i].Pkg < res[j].Pkg
	})
	return res
}
