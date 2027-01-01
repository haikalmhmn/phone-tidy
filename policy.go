package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// The app list comes from the Universal Debloater Alliance (GPL-3.0).
//
//go:embed data/uad_lists.json
var builtinList []byte

var listURL = "https://raw.githubusercontent.com/Universal-Debloater-Alliance/universal-android-debloater-next-generation/main/resources/assets/uad_lists.json"

type listEntry struct {
	Description string   `json:"description"`
	NeededBy    []string `json:"neededBy"`
	Removal     string   `json:"removal"`
}

// Levels, from harmless to forbidden.
const (
	levelSafe    = "safe"
	levelCheck   = "check"
	levelRisky   = "risky"
	levelUnknown = "unknown"
	levelNever   = "never"
	levelYours   = "yours" // installed by the person, never suggested
)

var rank = map[string]int{"Recommended": 1, "Advanced": 2, "Expert": 3, "Unsafe": 4}

var (
	listMu sync.RWMutex
	list   map[string]listEntry
)

func parseList(b []byte) (map[string]listEntry, error) {
	m := map[string]listEntry{}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	if len(m) < 1000 {
		return nil, errors.New("the app list looks incomplete")
	}
	for _, e := range m {
		if rank[e.Removal] == 0 {
			return nil, errors.New("the app list has an unknown label: " + e.Removal)
		}
	}
	return m, nil
}

// mergeList adds a downloaded list to the built-in one. Where they differ, the more careful label wins,
// so a bad download can never turn a protected app into a suggestion.
func mergeList(base, extra map[string]listEntry) map[string]listEntry {
	m := make(map[string]listEntry, len(base))
	for k, v := range base {
		m[k] = v
	}
	for k, v := range extra {
		if b, ok := m[k]; ok && rank[b.Removal] > rank[v.Removal] {
			v.Removal = b.Removal
		}
		m[k] = v
	}
	return m
}

func loadList() {
	base, err := parseList(builtinList)
	if err != nil {
		panic(err)
	}
	if b, err := os.ReadFile(filepath.Join(dataDir(), "applist.json")); err == nil {
		if extra, err := parseList(b); err == nil {
			base = mergeList(base, extra)
		}
	}
	listMu.Lock()
	list = base
	listMu.Unlock()
}

// refreshList fetches a newer app list at most once a day. Failing is fine: the last one stays.
func refreshList() {
	p := filepath.Join(dataDir(), "applist.json")
	if st, err := os.Stat(p); err == nil && time.Since(st.ModTime()) < 24*time.Hour {
		return
	}
	r, err := (&http.Client{Timeout: time.Minute}).Get(listURL)
	if err != nil {
		return
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, 20<<20))
	if err != nil || r.StatusCode != 200 {
		return
	}
	if _, err := parseList(b); err != nil {
		return
	}
	if writeFile(p, b) == nil {
		loadList()
	}
}

// protected apps keep the phone starting, calling, connecting or installing. Never touched, whatever the list says.
var protectedRe = regexp.MustCompile(`^(android|com\.android\.(systemui|settings|phone|shell|bluetooth|packageinstaller|permissioncontroller|externalstorage|certinstaller|keychain|sessionconfig|server\..*|providers\..*|networkstack.*|wifi.*|vpndialogs|location\.fused|documentsui|nfc|se|modulemetadata)` +
	`|com\.google\.android\.(gms|gsf|packageinstaller|permissioncontroller|networkstack.*|modulemetadata|documentsui|ext\.services|wifi.*|providers\..*|bluetooth)` +
	`|com\.samsung\.android\.(providers\..*|knox\..*|server\..*)|com\.sec\.(imsservice|phone|android\.provider\..*)` +
	`|com\.(miui\.(securitycenter|securitycore|securityadd|system)|xiaomi\.finddevice|lbe\.security\.miui|miui\.core)` +
	`|com\.(coloros|oplus)\.(safecenter|securitypermission)|com\.huawei\.systemmanager|com\.qualcomm\.qti\.(telephony|ims).*)$`)

var vitalNameRe = regexp.MustCompile(`(?i)(launcher|inputmethod|keyboard|honeyboard|swiftkey|\.home$|webview)`)

// Roles are the apps the phone is using right now for something it can't do without.
type Roles struct {
	Of      map[string]string // package to reason
	Certain bool              // keyboard and home screen were both identified
}

var compRe = regexp.MustCompile(`^([A-Za-z0-9_.]+)/\S+$`)

func readRoles(serial string) Roles {
	r := Roles{Of: map[string]string{}}
	get := func(cmd string) string { s, _ := shell(serial, cmd); return strings.TrimSpace(s) }
	comp := func(s, why string) bool {
		found := false
		for _, l := range strings.FieldsFunc(s, func(c rune) bool { return c == '\n' || c == ':' }) {
			if m := compRe.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
				r.Of[m[1]] = why
				found = true
			}
		}
		return found
	}
	plain := func(s, why string) {
		if pkgRe.MatchString(s) && strings.Contains(s, ".") {
			r.Of[s] = why
		}
	}
	comp(get("settings get secure enabled_accessibility_services"), "It is an accessibility service you have turned on")
	plain(get("settings get secure sms_default_application"), "It is your messages app")
	plain(get("settings get secure dialer_default_application"), "It is your phone app")
	plain(get("cmd role get-role-holders android.app.role.SMS"), "It is your messages app")
	plain(get("cmd role get-role-holders android.app.role.DIALER"), "It is your phone app")
	if m := regexp.MustCompile(`Current WebView package[^:]*: \(([\w.]+),`).FindStringSubmatch(get("dumpsys webviewupdate")); m != nil {
		r.Of[m[1]] = "Other apps use it to show web pages"
	}
	home := comp(get("cmd package resolve-activity --brief -a android.intent.action.MAIN -c android.intent.category.HOME"), "It is your home screen")
	ime := comp(get("settings get secure default_input_method"), "It is your keyboard")
	r.Certain = home && ime
	return r
}

// judge labels one app and gives the reason when it may not be touched.
func judge(pkg string, system bool, roles Roles) (level, desc, why string) {
	listMu.RLock()
	e, ok := list[pkg]
	listMu.RUnlock()
	desc = strings.TrimSpace(e.Description)
	if protectedRe.MatchString(pkg) || e.Removal == "Unsafe" {
		return levelNever, desc, "The phone needs it to work"
	}
	if why := roles.Of[pkg]; why != "" {
		return levelNever, desc, why
	}
	if !roles.Certain && vitalNameRe.MatchString(pkg) {
		return levelNever, desc, "It may be your keyboard or home screen, and the phone did not say"
	}
	if !system {
		return levelYours, desc, ""
	}
	if !ok {
		return levelUnknown, "", ""
	}
	return map[int]string{1: levelSafe, 2: levelCheck, 3: levelRisky}[rank[e.Removal]], desc, ""
}

func neededBy(pkg string, installed map[string]bool) []string {
	listMu.RLock()
	defer listMu.RUnlock()
	res := []string{}
	for _, n := range list[pkg].NeededBy {
		if installed[n] {
			res = append(res, n)
		}
	}
	return res
}
