package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type handler = func(map[string]string) (any, error)

// phone returns a recent reading, taking a new one when asked or when the last is old.
func (a *app) phone(serial string, fresh bool) (*Phone, error) {
	if err := a.known(serial); err != nil {
		return nil, err
	}
	a.mu.Lock()
	p := a.phones[serial]
	a.mu.Unlock()
	if p != nil && !fresh && time.Since(p.read) < 10*time.Minute {
		return p, nil
	}
	p, err := readPhone(serial)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.phones[serial] = p
	a.mu.Unlock()
	return p, nil
}

type groupView struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Count int    `json:"count"`
	Bytes int64  `json:"bytes"`
}

type bigFile struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

// more registers everything that works on a connected phone.
func (a *app) more(api func(string, handler)) {
	ok := map[string]bool{"ok": true}
	on := func(path string, f func(serial string, p *Phone, in map[string]string) (any, error)) {
		api(path, func(in map[string]string) (any, error) {
			p, err := a.phone(in["serial"], path == "phone")
			if err != nil {
				return nil, err
			}
			return f(in["serial"], p, in)
		})
	}
	on("phone", func(_ string, p *Phone, _ map[string]string) (any, error) { return p, nil })
	on("icons", func(s string, p *Phone, in map[string]string) (any, error) {
		n, _ := strconv.Atoi(in["from"])
		return a.loadFaces(s, p.ID).from(n), nil
	})
	on("change", func(s string, p *Phone, in map[string]string) (any, error) {
		return ok, p.change(s, in["pkg"], in["action"], in["risky"] == "yes")
	})
	on("undo", func(s string, p *Phone, in map[string]string) (any, error) { return ok, p.bringBack(s, in["pkg"]) })
	on("changes", func(_ string, p *Phone, _ map[string]string) (any, error) {
		c, err := readLog(p.ID)
		sort.SliceStable(c, func(i, j int) bool { return c[i].Time.After(c[j].Time) })
		return c, err
	})
	on("scan", func(s string, p *Phone, _ map[string]string) (any, error) {
		fs, err := listFiles(s)
		if err != nil {
			return nil, err
		}
		a.mu.Lock()
		a.files[s] = fs
		a.mu.Unlock()
		gs, at, big := []groupView{}, map[string]int{}, []bigFile{}
		for i, g := range groups {
			gs = append(gs, groupView{ID: g.ID, Name: g.Name})
			at[g.ID] = i
		}
		for _, f := range fs {
			g := &gs[at[groupOf(f.Path)]]
			g.Count++
			g.Bytes += f.Size
			if f.Size >= 50e6 {
				big = append(big, bigFile{f.Path, f.Size})
			}
		}
		sort.Slice(big, func(i, j int) bool { return big[i].Bytes > big[j].Bytes })
		return map[string]any{"groups": gs, "big": big[:min(len(big), 100)], "folder": filepath.Join(backupRoot(), p.folder())}, nil
	})
	on("backup", func(s string, p *Phone, in map[string]string) (any, error) {
		picks := map[string]bool{}
		for _, x := range strings.Split(in["picks"], ",") {
			picks[x] = x != ""
		}
		return ok, a.start("Backing up "+p.Name(), func(j *Job) (string, error) { return a.backup(j, s, p, picks) })
	})
	on("copy-back", func(s string, p *Phone, in map[string]string) (any, error) {
		return ok, a.start("Copying files back", func(j *Job) (string, error) { return a.copyBack(j, s, in["folder"]) })
	})
	on("move", func(s string, p *Phone, in map[string]string) (any, error) {
		a.mu.Lock()
		fs := a.files[s]
		a.mu.Unlock()
		for _, f := range fs { // only files from our own listing
			if f.Path == in["path"] {
				return ok, a.start("Moving a file to this computer", func(j *Job) (string, error) { return a.moveToPC(j, s, p, f) })
			}
		}
		return nil, errText("Scan the phone again first.")
	})
	on("health", func(s string, p *Phone, _ map[string]string) (any, error) { return health(s, p) })
	on("caches", func(s string, _ *Phone, _ map[string]string) (any, error) {
		n, err := clearCaches(s)
		return map[string]int64{"freed": n}, err
	})
	on("screenshot", func(s string, _ *Phone, _ map[string]string) (any, error) {
		p, err := screenshot(s)
		return map[string]string{"path": p}, err
	})
	on("reboot", func(s string, _ *Phone, _ map[string]string) (any, error) {
		_, err := adb(20*time.Second, "-s", s, "reboot")
		return ok, err
	})

	api("job", func(map[string]string) (any, error) {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.job.view(), nil
	})
	api("job-stop", func(map[string]string) (any, error) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.job != nil {
			a.job.cancel()
		}
		return ok, nil
	})
	api("places", func(map[string]string) (any, error) {
		return map[string]any{"root": backupRoot(), "backups": listBackups()}, nil
	})
	api("set-place", func(in map[string]string) (any, error) {
		if a.busy() {
			return nil, errText("Wait for the current task to finish first.")
		}
		return ok, setBackupRoot(in["dir"])
	})
	api("open-place", func(map[string]string) (any, error) {
		if err := os.MkdirAll(backupRoot(), 0o755); err != nil {
			return nil, err
		}
		openFolder(backupRoot())
		return ok, nil
	})
	api("update", func(map[string]string) (any, error) {
		upd.Lock()
		defer upd.Unlock()
		return upd.updateInfo, nil
	})
	api("update-check", func(map[string]string) (any, error) { return ok, checkUpdate() })
	api("restart", func(map[string]string) (any, error) {
		if a.busy() {
			return nil, errText("Wait for the current task to finish first.")
		}
		go func() {
			time.Sleep(300 * time.Millisecond) // let this answer reach the page
			changeMu.Lock()                    // never leave halfway through a change
			a.quit()
			if relaunch(a.host[strings.LastIndex(a.host, ":")+1:]) == nil {
				os.Exit(0)
			}
			os.Exit(1)
		}()
		return ok, nil
	})
}

func (a *app) busy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.job.running()
}

// upload receives one app installer from the page and installs it.
func (a *app) upload(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Token") != a.token {
		http.Error(w, "forbidden", 403)
		return
	}
	err := func() error {
		serial := r.URL.Query().Get("serial")
		if err := a.known(serial); err != nil {
			return err
		}
		f, err := os.CreateTemp("", "phonetidy-*.apk")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		_, err = io.Copy(f, r.Body)
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil {
			return err
		}
		out, err := installFiles(serial, "", []string{f.Name()})
		if err == nil && !strings.Contains(out, "Success") {
			err = errText(firstLine(out, "the phone refused the app"))
		}
		return err
	}()
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(422)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	io.WriteString(w, `{"ok":true}`)
}
