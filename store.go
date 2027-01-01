package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Everything the app remembers lives in dataDir, away from the program file, so updates never touch it.

func writeFile(p string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(f.Name(), p)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

func writeJSON(p string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	return writeFile(p, b)
}

// readJSON leaves v alone when the file does not exist.
func readJSON(p string, v any) error {
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

type settings struct {
	BackupDir string `json:"backupDir"`
}

var settingsMu sync.Mutex

func settingsPath() string { return filepath.Join(dataDir(), "settings.json") }

func backupRoot() string {
	settingsMu.Lock()
	defer settingsMu.Unlock()
	var s settings
	readJSON(settingsPath(), &s)
	if s.BackupDir != "" {
		return s.BackupDir
	}
	h, err := os.UserHomeDir()
	if err != nil {
		h = dataDir()
	}
	return filepath.Join(h, "Phone Tidy Backups")
}

func setBackupRoot(d string) error {
	d = strings.Trim(strings.TrimSpace(d), `"`)
	if !filepath.IsAbs(d) {
		return errText("give the full folder path, such as D:\\Phone backups")
	}
	if err := os.MkdirAll(d, 0o755); err != nil {
		return errText("that folder can't be used: " + err.Error())
	}
	settingsMu.Lock()
	defer settingsMu.Unlock()
	return writeJSON(settingsPath(), settings{BackupDir: filepath.Clean(d)})
}

type errText string

func (e errText) Error() string { return string(e) }
