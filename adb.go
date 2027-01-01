package main

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func exe(n string) string {
	if runtime.GOOS == "windows" {
		return n + ".exe"
	}
	return n
}

func dataDir() string {
	d, err := os.UserCacheDir() // %LocalAppData% on Windows
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, "PhoneTidy")
}

// findADB prefers the copy this app downloaded, then one on the PATH.
func findADB() string {
	if p := os.Getenv("PHONETIDY_ADB"); p != "" {
		return p
	}
	p := filepath.Join(dataDir(), "platform-tools", exe("adb"))
	if _, err := os.Stat(p); err == nil {
		return p
	}
	if p, err := exec.LookPath("adb"); err == nil {
		return p
	}
	return ""
}

func adb(timeout time.Duration, args ...string) (string, error) {
	return adbCtx(context.Background(), timeout, args...)
}

func adbCtx(parent context.Context, timeout time.Duration, args ...string) (string, error) {
	b, err := run(parent, timeout, true, args)
	out := strings.ReplaceAll(string(b), "\r\n", "\n")
	if err == errSlow {
		return out, err
	}
	if err != nil {
		return out, errors.New(firstLine(out, err.Error()))
	}
	return out, nil
}

func adbBytes(timeout time.Duration, args ...string) ([]byte, error) {
	return run(context.Background(), timeout, false, args)
}

const errStuck = errText("Google's connection tool (adb) on this computer isn't answering. Close other Android programs, or restart the computer, then open Phone Tidy again")

var errSlow = errText("the phone took too long to answer")

func run(parent context.Context, timeout time.Duration, both bool, args []string) ([]byte, error) {
	p := findADB()
	if p == "" {
		return nil, errText("the Android connection tool isn't installed yet")
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	c := exec.CommandContext(ctx, p, args...)
	hideWindow(c)
	c.WaitDelay = 2 * time.Second // the adb server can keep our pipe open
	f := c.Output
	if both {
		f = c.CombinedOutput
	}
	b, err := f()
	if parent.Err() != nil {
		return b, errText("stopped")
	}
	if ctx.Err() != nil {
		if len(args) > 0 && (args[0] == "devices" || args[0] == "mdns" || args[0] == "version") {
			return b, errStuck // these never talk to the phone
		}
		return b, errSlow
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	return b, err
}

func firstLine(s, def string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "*") {
			return l
		}
	}
	return def
}

func shell(serial, cmd string) (string, error) {
	return adb(30*time.Second, "-s", serial, "shell", cmd)
}

// query is shell for commands that only read. Old Android now and then reports a failure for a command
// that worked, so it asks again before giving up.
func query(serial, cmd string) (out string, err error) {
	for i := range 3 {
		if i > 0 {
			time.Sleep(300 * time.Millisecond)
		}
		if out, err = shell(serial, cmd); err == nil || errors.Is(err, errSlow) {
			break
		}
	}
	return out, err
}

// pair and connect report failure in their text, sometimes with exit code 0.
func pair(addr, code string) error {
	out, err := adb(20*time.Second, "pair", addr, code)
	if err == nil && !strings.Contains(out, "Successfully paired") {
		err = errors.New(firstLine(out, "pairing failed"))
	}
	return err
}

func connect(addr string) error {
	out, err := adb(20*time.Second, "connect", addr)
	if err == nil && !strings.Contains(out, "connected to") {
		err = errors.New(firstLine(out, "could not connect"))
	}
	return err
}

// Phone is a snapshot. Reading it changes nothing on the phone.
type Phone struct {
	ID       string `json:"id"` // hardware serial, names the folders on this computer
	User     string `json:"-"`
	read     time.Time
	Brand    string   `json:"brand"`
	Model    string   `json:"model"`
	Android  string   `json:"android"`
	SDK      int      `json:"sdk"`
	Patch    string   `json:"patch"`
	Total    int64    `json:"total"`
	Free     int64    `json:"free"`
	RAM      int64    `json:"ram"`
	Battery  int      `json:"battery"`
	Apps     []App    `json:"apps"`
	HasSizes bool     `json:"hasSizes"`
	Warnings []string `json:"warnings"`
}

// Name is what people call the phone.
func (p *Phone) Name() string {
	if strings.HasPrefix(strings.ToLower(p.Model), strings.ToLower(p.Brand)) {
		return p.Model
	}
	return p.Brand + " " + p.Model
}

func (p *Phone) folder() string {
	id := p.ID
	if len(id) > 4 {
		id = id[len(id)-4:]
	}
	return safeName(p.Name() + " " + id)
}

func prop(serial, name string) string {
	s, err := shell(serial, "getprop "+name)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

func readPhone(serial string) (*Phone, error) {
	brand, err := query(serial, "getprop ro.product.manufacturer")
	if err != nil {
		return nil, err
	}
	p := &Phone{Brand: strings.TrimSpace(brand), Battery: -1, Warnings: []string{}}
	for _, n := range []string{"ro.product.marketname", "ro.config.marketing_name", "ro.vendor.oplus.market.name", "ro.product.model"} {
		if p.Model = prop(serial, n); p.Model != "" {
			break
		}
	}
	p.Android = prop(serial, "ro.build.version.release")
	p.SDK, _ = strconv.Atoi(prop(serial, "ro.build.version.sdk"))
	p.Patch = prop(serial, "ro.build.version.security_patch")

	if s, err := shell(serial, "df -k /data || df /data"); err == nil {
		p.Total, p.Free = parseDF(s)
	}
	if p.Total == 0 {
		p.Warnings = append(p.Warnings, "This phone did not report its storage.")
	}
	if s, err := shell(serial, "cat /proc/meminfo"); err == nil {
		kb, _ := strconv.ParseInt(strings.TrimSuffix(field(s, "MemTotal"), " kB"), 10, 64)
		p.RAM = kb * 1024
	}
	if s, err := shell(serial, "dumpsys battery"); err == nil {
		if v, err := strconv.Atoi(field(s, "level")); err == nil {
			p.Battery = v
		}
	}

	if p.ID = prop(serial, "ro.serialno"); p.ID == "" {
		p.ID = serial
	}
	user := "0"
	if s, err := shell(serial, "am get-current-user"); err == nil {
		if _, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			user = strings.TrimSpace(s)
		}
	}
	list := func(flag string) (map[string]bool, error) {
		s, err := query(serial, "pm list packages "+flag+" --user "+user)
		m := parsePackages(s)
		if err != nil || len(m) == 0 && flag == "-s" {
			if s2, err2 := query(serial, "pm list packages "+flag); err2 == nil {
				return parsePackages(s2), nil
			}
		}
		return m, err
	}
	sys, err := list("-s")
	if err != nil {
		return nil, fmt.Errorf("could not list the apps: %w", err)
	}
	usr, err := list("-3")
	if err != nil {
		return nil, fmt.Errorf("could not list the apps: %w", err)
	}
	dis, err := list("-d")
	if err != nil {
		p.Warnings = append(p.Warnings, "This phone did not say which apps are disabled.")
	}
	gone := map[string]bool{} // built in, but removed for this user
	if all, err := list("-s -u"); err == nil {
		for x := range all {
			if !sys[x] && !usr[x] {
				gone[x] = true
			}
		}
	}
	sizes := map[string]int64{}
	if s, err := shell(serial, "dumpsys diskstats"); err == nil {
		sizes = parseDiskstats(s)
	}
	p.User = user
	p.HasSizes = len(sizes) > 0
	p.Apps = buildApps(sys, usr, dis, gone, sizes)
	if colorOS(p.Brand) {
		p.Warnings = append(p.Warnings, "If turning apps off is refused:"+permissionHint)
	}
	roles := readRoles(serial)
	if !roles.Certain {
		p.Warnings = append(p.Warnings, "The phone did not say which keyboard and home screen it uses, so every app that looks like one is protected.")
	}
	here := map[string]bool{}
	for _, x := range p.Apps {
		here[x.Pkg] = x.State == "on"
	}
	for i := range p.Apps {
		x := &p.Apps[i]
		x.Level, x.Desc, x.Why = judge(x.Pkg, x.System, roles)
		x.NeededBy = neededBy(x.Pkg, here)
	}
	p.read = time.Now()
	return p, nil
}

const toolsURL = "https://dl.google.com/android/repository/platform-tools-latest-"

func installADB() error {
	goos := runtime.GOOS
	c := http.Client{Timeout: 10 * time.Minute}
	r, err := c.Get(toolsURL + goos + ".zip")
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return fmt.Errorf("Google's server answered %s", r.Status)
	}
	if err := os.MkdirAll(dataDir(), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dataDir(), "tools-*.zip")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = io.Copy(f, r.Body)
	f.Close()
	if err != nil {
		return err
	}
	return unzipTools(f.Name(), dataDir())
}

// unzipTools extracts next to the final folder and renames, so a cut-off run leaves no half copy.
func unzipTools(zipPath, dir string) error {
	z, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer z.Close()
	tmp, err := os.MkdirTemp(dir, "new-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, e := range z.File {
		if !filepath.IsLocal(filepath.FromSlash(e.Name)) {
			return fmt.Errorf("unexpected path in download: %s", e.Name)
		}
		p := filepath.Join(tmp, filepath.FromSlash(e.Name))
		if e.FileInfo().IsDir() {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := extract(e, p); err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(tmp, "platform-tools", exe("adb"))); err != nil {
		return errors.New("the download did not contain adb")
	}
	dst := filepath.Join(dir, "platform-tools")
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	return os.Rename(filepath.Join(tmp, "platform-tools"), dst)
}

func extract(e *zip.File, p string) error {
	r, err := e.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	w, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err = io.Copy(w, r); err != nil {
		w.Close()
		return err
	}
	return w.Close()
}
