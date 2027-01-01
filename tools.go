package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Check struct {
	Name  string `json:"name"`
	Value string `json:"value"`
	Note  string `json:"note"`
	Bad   bool   `json:"bad"`
}

var healthWord = map[string]string{"2": "Good", "3": "Overheating", "4": "Worn out", "5": "Over voltage", "6": "Failing", "7": "Cold"}

var (
	asocRe  = regexp.MustCompile(`mSavedBatteryAsoc[:=]\s*(\d+)`)
	cycleRe = regexp.MustCompile(`(?im)^\s*(?:cycle count|mSavedBatteryUsage)\s*[:=]\s*(\d+)`)
)

func health(serial string, p *Phone) ([]Check, error) {
	b, err := shell(serial, "dumpsys battery")
	if err != nil {
		return nil, err
	}
	res := []Check{}
	add := func(n, v, note string, bad bool) { res = append(res, Check{n, v, note, bad}) }
	if w := healthWord[field(b, "health")]; w != "" {
		add("Battery condition", w, "What the phone itself reports", w != "Good")
	}
	if m := asocRe.FindStringSubmatch(b); m != nil {
		if v, _ := strconv.Atoi(m[1]); v > 0 && v <= 100 {
			add("Battery capacity left", m[1]+"%", "Compared with new, as Samsung estimates it", v < 80)
		}
	}
	if m := cycleRe.FindStringSubmatch(b); m != nil {
		v, _ := strconv.Atoi(m[1])
		if strings.Contains(m[0], "mSaved") {
			v /= 100 // Samsung stores hundredths
		}
		if v > 0 {
			add("Charge cycles", strconv.Itoa(v), "Many batteries are noticeably weaker after 500 to 1,000", v > 800)
		}
	}
	if t, err := strconv.ParseFloat(field(b, "temperature"), 64); err == nil {
		add("Battery temperature", fmt.Sprintf("%.1f °C", t/10), "Above 40 °C is hot", t > 400)
	}
	if p.Total > 0 {
		pc := 100 * p.Free / p.Total
		add("Free storage", fmt.Sprintf("%d%%", pc), "Phones slow down when little is left", pc < 10)
	}
	if s, err := shell(serial, "cat /proc/meminfo"); err == nil {
		if kb, err := strconv.ParseInt(strings.TrimSuffix(field(s, "MemAvailable"), " kB"), 10, 64); err == nil {
			add("Memory free now", human(kb*1024), "", false)
		}
	}
	if s, err := shell(serial, "cat /proc/uptime"); err == nil {
		if f := strings.Fields(s); len(f) > 0 {
			if v, err := strconv.ParseFloat(f[0], 64); err == nil {
				d := int(v / 86400)
				add("Time since restart", fmt.Sprintf("%d days", d), "A restart now and then clears small problems", d >= 14)
			}
		}
	}
	if t, err := time.Parse("2006-01-02", p.Patch); err == nil {
		old := time.Since(t) > 183*24*time.Hour
		note := ""
		if old {
			note = "More than 6 months old. Look for a system update in Settings"
		}
		add("Security update", p.Patch, note, old)
	}
	return res, nil
}

const errNoCaches = errText("This phone doesn't let a computer clear temporary files. Use Storage in the phone's Settings instead.")

// clearCaches asks Android to drop temporary files. Apps rebuild them, and no personal data is touched.
func clearCaches(serial string) (int64, error) {
	free := func() int64 {
		s, _ := shell(serial, "df -k /data || df /data")
		_, f := parseDF(s)
		return f
	}
	before := free()
	out, err := adb(3*time.Minute, "-s", serial, "shell", "pm trim-caches 4096G")
	if strings.Contains(out, "CLEAR_APP_CACHE") {
		return 0, errNoCaches
	}
	if err != nil {
		return 0, err
	}
	if strings.Contains(out, "Error") || strings.Contains(out, "Exception") {
		return 0, errText("the phone refused: " + firstLine(out, ""))
	}
	return max(0, free()-before), nil
}

func screenshot(serial string) (string, error) {
	dir := filepath.Join(backupRoot(), "Screenshots")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	b, err := adbBytes(30*time.Second, "-s", serial, "exec-out", "screencap -p")
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(string(b), "\x89PNG") {
		return "", errText("the phone did not send a picture")
	}
	p := filepath.Join(dir, time.Now().Format("2006-01-02 15.04.05")+".png")
	return p, os.WriteFile(p, b, 0o644)
}
