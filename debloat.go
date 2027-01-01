package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var pkgRe = regexp.MustCompile(`^[A-Za-z0-9_]+(\.[A-Za-z0-9_]+)*$`)

// Change is one line of the undo log.
type Change struct {
	ID     string    `json:"id"`
	Time   time.Time `json:"time"`
	Pkg    string    `json:"pkg"`
	Action string    `json:"action"` // off, remove
	User   string    `json:"user"`
	System bool      `json:"system"`
	Path   string    `json:"path"`  // where a built-in app lives on the phone
	Saved  []string  `json:"saved"` // installer copies on this computer
	State  string    `json:"state"` // started, done, failed, undone
	Error  string    `json:"error"`
}

var changeMu sync.Mutex // one change to a phone at a time

func logPath(id string) string {
	return filepath.Join(dataDir(), "phones", safeName(id), "changes.json")
}

func readLog(id string) ([]Change, error) {
	c := []Change{}
	err := readJSON(logPath(id), &c)
	return c, err
}

func saveChange(id string, c Change) error {
	all, err := readLog(id)
	if err != nil {
		return fmt.Errorf("the undo list can't be read, so nothing was changed: %w", err)
	}
	for i := range all {
		if all[i].ID == c.ID {
			all[i] = c
			return writeJSON(logPath(id), all)
		}
	}
	return writeJSON(logPath(id), append(all, c))
}

// appState asks the phone again instead of trusting an old list. It returns on, off, removed or absent.
func appState(serial, user, pkg string) (string, error) {
	q := func(flag string) (bool, error) {
		s, err := query(serial, "pm list packages "+flag+" --user "+user+" "+pkg)
		if err != nil {
			return false, err
		}
		return parsePackages(s)[pkg], nil
	}
	if in, err := q(""); err != nil {
		return "", err
	} else if in {
		if off, err := q("-d"); err != nil {
			return "", err
		} else if off {
			return "off", nil
		}
		return "on", nil
	}
	if u, err := q("-u"); err == nil && u {
		return "removed", nil
	}
	return "absent", nil
}

// change turns one app off or removes it for the current user, after checking that it is allowed.
func (p *Phone) change(serial, pkg, action string, risky bool) error {
	changeMu.Lock()
	defer changeMu.Unlock()
	if !pkgRe.MatchString(pkg) || action != "off" && action != "remove" {
		return errText("bad request")
	}
	var a *App
	for i := range p.Apps {
		if p.Apps[i].Pkg == pkg {
			a = &p.Apps[i]
		}
	}
	if a == nil {
		return errText("that app is not on this phone")
	}
	level, _, why := judge(pkg, a.System, readRoles(serial))
	switch {
	case level == levelNever:
		return errText("Protected: " + why + ".")
	case (level == levelRisky || level == levelUnknown) && !risky:
		return errText("This app is marked risky. Turn on “Allow risky apps” first.")
	case a.System && action == "remove" && p.SDK < 26:
		return errText("Android 7 and older can't reliably bring back a removed built-in app. Turn it off instead.")
	}
	st, err := appState(serial, p.User, pkg)
	if err != nil {
		return err
	}
	if st == "removed" || st == "absent" || st == "off" && action == "off" {
		return nil // already so
	}
	c := Change{ID: randHex(8), Time: time.Now(), Pkg: pkg, Action: action, User: p.User, System: a.System, State: "started"}
	paths, err := apkPaths(serial, p.User, pkg)
	if err != nil {
		return err
	}
	if a.System {
		for _, x := range paths {
			if !strings.HasPrefix(x, "/data/") {
				c.Path = x
				break
			}
		}
	} else if action == "remove" {
		// Keep the installer, or there is nothing to undo with.
		dir := filepath.Join(filepath.Dir(logPath(p.ID)), "removed-apps", pkg+"-"+c.ID)
		if c.Saved, err = pullAPKs(serial, paths, dir); err != nil {
			os.RemoveAll(dir)
			return fmt.Errorf("nothing was removed, because its installer could not be saved first: %w", err)
		}
	}
	// Write the undo entry before touching the phone, so a crash or a dropped connection stays undoable.
	if err := saveChange(p.ID, c); err != nil {
		return err
	}
	want := "off"
	cmd := "pm disable-user --user " + p.User + " " + pkg
	if action == "remove" {
		want, cmd = "removed", "pm uninstall --user "+p.User+" "+pkg
	}
	out, err := shell(serial, cmd)
	got, err2 := appState(serial, p.User, pkg)
	if err2 != nil {
		return fmt.Errorf("the phone stopped answering, so check Undo after reconnecting: %w", err2)
	}
	if got == want || want == "removed" && got == "absent" {
		c.State = "done"
		return saveChange(p.ID, c)
	}
	c.State = "failed"
	c.Error = firstLine(out, "the phone refused")
	if err != nil {
		c.Error = err.Error()
	}
	saveChange(p.ID, c)
	hint := ""
	if action == "off" {
		hint = " Some phones block turning apps off. Removing may still work."
	}
	if colorOS(p.Brand) {
		hint = permissionHint
	}
	return errText("The phone refused: " + c.Error + "." + hint)
}

// realme, Oppo and OnePlus share a switch that stops computers from changing apps.
func colorOS(brand string) bool {
	switch strings.ToLower(brand) {
	case "realme", "oppo", "oneplus":
		return true
	}
	return false
}

const permissionHint = " On this brand, open Developer options, scroll to the bottom and turn on “Disable permission monitoring” (on some versions “Disable system optimization”). Then reconnect and try again. Turn it back off when you are done."

// bringBack undoes off and removed, whether or not this app made the change.
func (p *Phone) bringBack(serial, pkg string) error {
	changeMu.Lock()
	defer changeMu.Unlock()
	if !pkgRe.MatchString(pkg) {
		return errText("bad request")
	}
	all, err := readLog(p.ID)
	if err != nil {
		return err
	}
	var last Change // the newest entry that can help
	for _, c := range all {
		if c.Pkg == pkg && c.State != "undone" && c.State != "failed" {
			last = c
		}
	}
	st, err := appState(serial, p.User, pkg)
	if err != nil {
		return err
	}
	var out string
	if st == "removed" || st == "absent" {
		if len(last.Saved) > 0 {
			out, err = installFiles(serial, p.User, last.Saved)
		} else {
			if out, err = shell(serial, "cmd package install-existing --user "+p.User+" "+pkg); last.Path != "" {
				if s, e := appState(serial, p.User, pkg); e == nil && s != "on" && s != "off" {
					out, err = shell(serial, "pm install -r --user "+p.User+" "+quote(last.Path))
				}
			}
		}
		if st, err2 := appState(serial, p.User, pkg); err2 != nil {
			return err2
		} else if st == "removed" || st == "absent" {
			msg := firstLine(out, "no reason given")
			if err != nil {
				msg = err.Error()
			}
			return errText("The phone could not bring it back: " + msg + ". You may be able to get it from the Play Store.")
		}
	}
	if st, err = appState(serial, p.User, pkg); err != nil {
		return err
	}
	if st == "off" {
		out, err = shell(serial, "pm enable --user "+p.User+" "+pkg)
		if st, _ = appState(serial, p.User, pkg); st != "on" {
			if err != nil {
				out = err.Error()
			}
			return errText("The phone could not turn it back on: " + firstLine(out, "no reason given"))
		}
	}
	for _, c := range all {
		if c.Pkg == pkg && (c.State == "done" || c.State == "started") {
			c.State = "undone"
			if err := saveChange(p.ID, c); err != nil {
				return err
			}
		}
	}
	return nil
}

func apkPaths(serial, user, pkg string) ([]string, error) {
	s, err := shell(serial, "pm path --user "+user+" "+pkg)
	if err != nil || !strings.Contains(s, "package:") { // --user is newer than some phones
		s, err = shell(serial, "pm path "+pkg)
	}
	if err != nil {
		return nil, err
	}
	res := []string{}
	for _, l := range strings.Split(s, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "package:"); ok {
			res = append(res, v)
		}
	}
	if len(res) == 0 {
		return nil, errText("the phone did not say where the app is stored")
	}
	return res, nil
}

func pullAPKs(serial string, paths []string, dir string) ([]string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	res := []string{}
	for _, x := range paths {
		dst := filepath.Join(dir, safeName(x[strings.LastIndex(x, "/")+1:]))
		if _, err := adb(10*time.Minute, "-s", serial, "pull", x, dst); err != nil {
			if catAPK(serial, x, dst) != nil {
				return nil, err
			}
		}
		if st, err := os.Stat(dst); err != nil || st.Size() == 0 {
			return nil, errText("the saved installer is empty")
		}
		res = append(res, dst)
	}
	return res, nil
}

// catAPK is for phones such as Android 7, where pull can't see installed apps but the shell can.
func catAPK(serial, path, dst string) error {
	b, err := adbBytes(10*time.Minute, "-s", serial, "exec-out", "cat "+quote(path))
	if err != nil {
		return err
	}
	if _, err := zip.NewReader(bytes.NewReader(b), int64(len(b))); err != nil { // cut off, or an error message
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}

func installFiles(serial, user string, files []string) (string, error) {
	cmd := "install"
	if len(files) > 1 {
		cmd = "install-multiple"
	}
	args := []string{"-s", serial, cmd, "-r"}
	if user != "" {
		args = append(args, "--user", user)
	}
	return adb(10*time.Minute, append(args, files...)...)
}

// quote makes a phone file name safe to use in a shell command.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
