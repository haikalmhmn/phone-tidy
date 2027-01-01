package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	version    = "0.0.0" // set when building
	releaseURL = "https://api.github.com/repos/haikalmhmn/phone-tidy/releases/latest"
	selfPath   = func() string { p, _ := os.Executable(); return p }()
)

type updateInfo struct {
	Current string `json:"current"`
	Ready   string `json:"ready"` // version now in place, used from the next start
	Note    string `json:"note"`
}

var upd struct {
	sync.Mutex
	updateInfo
}

func setUpdate(ready, note string) {
	upd.Lock()
	defer upd.Unlock()
	if ready != "" {
		upd.Ready = ready
	}
	upd.Note = note
}

// newer compares versions like 1.10.0 and 1.9.2. Anything else never counts as newer.
func newer(a, b string) bool {
	x, y := strings.Split(strings.TrimPrefix(a, "v"), "."), strings.Split(strings.TrimPrefix(b, "v"), ".")
	if len(x) != 3 || len(y) != 3 {
		return false
	}
	var diff int // from the first part that differs
	for i := range x {
		m, e1 := strconv.Atoi(x[i])
		n, e2 := strconv.Atoi(y[i])
		if e1 != nil || e2 != nil {
			return false
		}
		if diff == 0 {
			diff = m - n
		}
	}
	return diff > 0
}

// checkUpdate installs a newer release in place. The running copy keeps going until the next start.
func checkUpdate() error {
	c := http.Client{Timeout: 10 * time.Minute}
	r, err := c.Get(releaseURL)
	if err != nil {
		return errText("Could not check for updates. Is the computer online?")
	}
	defer r.Body.Close()
	if r.StatusCode == 404 {
		return errText("No updates have been published yet.")
	}
	if r.StatusCode != 200 {
		return errText("Could not check for updates: " + r.Status)
	}
	var rel struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name   string `json:"name"`
			URL    string `json:"browser_download_url"`
			Digest string `json:"digest"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 5<<20)).Decode(&rel); err != nil {
		return err
	}
	upd.Lock()
	have := version
	if upd.Ready != "" {
		have = upd.Ready
	}
	upd.Unlock()
	if !newer(rel.Tag, have) {
		setUpdate("", "You have the newest version.")
		return nil
	}
	for _, as := range rel.Assets {
		if as.Name != "PhoneTidy.exe" {
			continue
		}
		sum, ok := strings.CutPrefix(as.Digest, "sha256:")
		if !ok || len(sum) != 64 {
			return errText("The update has no checksum, so it was not installed.")
		}
		if err := fetchAndSwap(&c, as.URL, sum); err != nil {
			return fmt.Errorf("the update could not be installed, and this version still works: %w", err)
		}
		v := strings.TrimPrefix(rel.Tag, "v")
		setUpdate(v, "")
		return nil
	}
	return errText("The newest release has no Windows file yet.")
}

func fetchAndSwap(c *http.Client, url, sum string) error {
	r, err := c.Get(url)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return errText(r.Status)
	}
	next, old := selfPath+".new", selfPath+".old"
	defer os.Remove(next)
	f, err := os.OpenFile(next, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), r.Body)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != strings.ToLower(sum) {
		return errText("the download did not match its checksum")
	}
	// Windows lets a running program be renamed, though not overwritten.
	if os.Remove(old); fileExists(old) {
		old = selfPath + "." + randHex(3) + ".old"
	}
	if err := os.Rename(selfPath, old); err != nil {
		return err
	}
	if err := os.Rename(next, selfPath); err != nil {
		if e := os.Rename(old, selfPath); e != nil {
			return fmt.Errorf("%w (the program is now called %s)", err, old)
		}
		return err
	}
	return nil
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// cleanOld removes the previous version once it has stopped running.
func cleanOld() {
	for range 10 {
		left := false
		dir, base := splitPath(selfPath)
		es, _ := os.ReadDir(dir)
		for _, e := range es {
			if n := e.Name(); strings.HasPrefix(n, base+".") && strings.HasSuffix(n, ".old") {
				left = os.Remove(dir+string(os.PathSeparator)+n) != nil || left
			}
		}
		if !left {
			return
		}
		time.Sleep(time.Second)
	}
}

func splitPath(p string) (string, string) {
	i := strings.LastIndexByte(p, os.PathSeparator)
	return p[:max(i, 0)], p[i+1:]
}

func updateLoop() {
	for {
		if err := checkUpdate(); err != nil {
			setUpdate("", err.Error())
		}
		time.Sleep(6 * time.Hour)
	}
}

// relaunch starts the program file again on the same port, so the open page can simply reload.
func relaunch(port string) error {
	c := exec.Command(selfPath)
	c.Env = append(os.Environ(), "PHONETIDY_PORT="+port, "PHONETIDY_NO_BROWSER=1", "PHONETIDY_RESTART=1")
	return c.Start()
}
