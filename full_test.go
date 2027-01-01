package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func flag(d, name string)   { os.WriteFile(filepath.Join(d, name), nil, 0o600) }
func unflag(d, name string) { os.Remove(filepath.Join(d, name)) }

func get(t *testing.T) *Phone {
	t.Helper()
	p, err := readPhone("X")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *Phone) app(pkg string) App {
	for _, a := range p.Apps {
		if a.Pkg == pkg {
			return a
		}
	}
	return App{}
}

func calls(d string) string { b, _ := os.ReadFile(d + "/calls.log"); return string(b) }

func TestLabels(t *testing.T) {
	fake(t)
	p := get(t)
	for pkg, want := range map[string]string{
		"com.samsung.android.bixby.agent": levelSafe, "com.android.systemui": levelNever, "com.google.android.gms": levelNever,
		"com.sec.android.app.launcher": levelNever, "com.samsung.android.honeyboard": levelNever, "com.google.android.webview": levelNever,
		"com.vendor.mystery": levelUnknown, "com.whatsapp": levelYours,
	} {
		if a := p.app(pkg); a.Level != want {
			t.Errorf("%s: %s, want %s", pkg, a.Level, want)
		}
	}
}

func TestNothingVitalIsEverSuggested(t *testing.T) {
	fake(t)
	for pkg, e := range list {
		lv, _, _ := judge(pkg, true, Roles{Of: map[string]string{}, Certain: true})
		if e.Removal == "Unsafe" && lv != levelNever {
			t.Errorf("%s is unsafe but %s", pkg, lv)
		}
	}
	bad := map[string]listEntry{"com.android.systemui": {Removal: "Recommended"}, "com.new.app": {Removal: "Advanced"}}
	if m := mergeList(list, bad); m["com.android.systemui"].Removal != "Unsafe" || m["com.new.app"].Removal != "Advanced" {
		t.Fatal("a downloaded list weakened a protected label")
	}
}

func TestProtectedAppsAreRefusedByTheServer(t *testing.T) {
	d := fake(t)
	p := get(t)
	for _, pkg := range []string{"com.android.systemui", "com.samsung.android.honeyboard", "com.sec.android.app.launcher", "android", "x; reboot", "com.not.there"} {
		for _, act := range []string{"off", "remove"} {
			if p.change("X", pkg, act, true) == nil {
				t.Errorf("%s %s was allowed", act, pkg)
			}
		}
	}
	if p.change("X", "com.vendor.mystery", "off", false) == nil {
		t.Error("risky app allowed without permission")
	}
	if c := calls(d); strings.Contains(c, "disable-user") || strings.Contains(c, "uninstall") || strings.Contains(c, "reboot") {
		t.Fatal(c)
	}
}

func TestUnknownRolesProtectKeyboards(t *testing.T) {
	d := fake(t)
	flag(d, "norole")
	p := get(t)
	if p.app("com.samsung.android.honeyboard").Level != levelNever || p.app("com.sec.android.app.launcher").Level != levelNever || len(p.Warnings) == 0 {
		t.Fatal(p.app("com.samsung.android.honeyboard"), p.Warnings)
	}
}

func TestOffRemoveUndo(t *testing.T) {
	d := fake(t)
	const bixby, wa = "com.samsung.android.bixby.agent", "com.whatsapp"
	for _, c := range []struct{ pkg, act, want string }{{bixby, "off", "off"}, {bixby, "remove", "removed"}, {wa, "remove", ""}} {
		p := get(t)
		if err := p.change("X", c.pkg, c.act, false); err != nil {
			t.Fatal(err)
		}
		if got := get(t).app(c.pkg).State; got != c.want {
			t.Fatalf("%v: %q", c, got)
		}
		if err := p.bringBack("X", c.pkg); err != nil {
			t.Fatal(c, err)
		}
		if got := get(t).app(c.pkg).State; got != "on" {
			t.Fatalf("undo %v: %q", c, got)
		}
	}
	log, _ := readLog("R5CT10ABCDE")
	if len(log) != 3 || log[0].State != "undone" || log[2].State != "undone" || len(log[2].Saved) != 2 {
		t.Fatalf("%+v", log)
	}
	// Turned off first, then removed: undo must end with the app on.
	p := get(t)
	if p.change("X", bixby, "off", false) != nil || p.change("X", bixby, "remove", false) != nil || p.bringBack("X", bixby) != nil || get(t).app(bixby).State != "on" {
		t.Fatal("off then remove did not undo")
	}
	// Older way back in when install-existing does not work.
	flag(d, "noexisting")
	if p.change("X", bixby, "remove", false) != nil || p.bringBack("X", bixby) != nil || get(t).app(bixby).State != "on" {
		t.Fatal("fallback restore failed")
	}
}

func TestNoInstallerCopyMeansNoRemoval(t *testing.T) {
	d := fake(t)
	flag(d, "nopull")
	p := get(t)
	if p.change("X", "com.whatsapp", "remove", false) == nil || strings.Contains(calls(d), "pm uninstall") {
		t.Fatal("removed without a saved installer")
	}
}

func TestDroppedConnectionStaysUndoable(t *testing.T) {
	d := fake(t)
	flag(d, "drop")
	p := get(t)
	if p.change("X", "com.facebook.services", "remove", false) == nil {
		t.Fatal("should report the lost phone")
	}
	unflag(d, "drop")
	unflag(d, "unplugged")
	log, _ := readLog(p.ID)
	if len(log) != 1 || log[0].State != "started" {
		t.Fatalf("%+v", log)
	}
	if err := p.bringBack("X", "com.facebook.services"); err != nil || get(t).app("com.facebook.services").State != "on" {
		t.Fatal(err)
	}
}

func TestRefusalIsReported(t *testing.T) {
	d := fake(t)
	flag(d, "nodisable")
	err := get(t).change("X", "com.facebook.services", "off", false)
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatal(err)
	}
	if log, _ := readLog("R5CT10ABCDE"); log[0].State != "failed" {
		t.Fatal(log)
	}
}

func TestOldAndroidOnlyTurnsOff(t *testing.T) {
	d := fake(t)
	os.WriteFile(d+"/sdk", []byte("24"), 0o600)
	p := get(t)
	if p.change("X", "com.facebook.services", "remove", false) == nil {
		t.Fatal("removal allowed on Android 7")
	}
	if err := p.change("X", "com.facebook.services", "off", false); err != nil {
		t.Fatal(err)
	}
}

func put(t *testing.T, d, name, body string, mt int64) {
	t.Helper()
	p := filepath.Join(d, "sdcard", name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(p, time.Unix(mt, 0), time.Unix(mt, 0))
}

func wait(t *testing.T, a *app) *jobView {
	t.Helper()
	for range 400 {
		if !a.busy() {
			return a.job.view()
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("job did not finish")
	return nil
}

const wifi = "adb-R5CT10ABCDE-x1Y2z3._adb-tls-connect._tcp"

func doBackup(t *testing.T, a *app, p *Phone) *jobView {
	t.Helper()
	picks := map[string]bool{"photos": true, "docs": true, "media": true, "other": true, "apps": true}
	if err := a.start("b", func(j *Job) (string, error) { return a.backup(j, wifi, p, picks) }); err != nil {
		t.Fatal(err)
	}
	return wait(t, a)
}

func stock(t *testing.T, d string) int {
	for i := range 60 {
		put(t, d, fmt.Sprintf("DCIM/Camera/IMG_%03d.jpg", i), strings.Repeat("x", 1000+i), 1700000000+int64(i))
	}
	odd := []string{"DCIM/it's 50% \"fun\" $HOME.jpg", "DCIM/a:b?.jpg", "DCIM/a_b_.jpg", "DCIM/Photo.jpg", "DCIM/photo.jpg", "DCIM/con.txt",
		"DCIM/gambar cuti 🏖 北京.jpg", "DCIM/" + strings.Repeat("long", 40) + ".jpg", "Download/../Download/plain.pdf", "loose.txt",
		"Android/media/com.whatsapp/WhatsApp/Media/v.mp4", "DCIM/empty.jpg"}
	for i, n := range odd {
		body := "file " + n
		if strings.Contains(n, "empty") {
			body = ""
		}
		put(t, d, n, body, 1710000000+int64(i))
	}
	put(t, d, "Android/data/secret.bin", "no", 1)
	put(t, d, "DCIM/.thumbnails/t.jpg", "no", 1)
	return 60 + len(odd)
}

func checkVault(t *testing.T, d, dir string, n int) *vault {
	t.Helper()
	v, err := openVault(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.man.Files) != n {
		t.Fatalf("%d files in the backup, want %d", len(v.man.Files), n)
	}
	lower := map[string]bool{}
	for p, s := range v.man.Files {
		a, _ := os.ReadFile(filepath.Join(d, "sdcard", p))
		b, err := os.ReadFile(v.abs(s.Local))
		if err != nil || string(a) != string(b) {
			t.Errorf("%s differs: %v", p, err)
		}
		if strings.ContainsAny(s.Local, `<>:"|?*\`) || lower[strings.ToLower(s.Local)] {
			t.Errorf("%s: bad Windows name %s", p, s.Local)
		}
		lower[strings.ToLower(s.Local)] = true
	}
	if m, _ := filepath.Glob(filepath.Join(dir, ".incoming-*")); len(m) > 0 {
		t.Error("left behind", m)
	}
	return v
}

func TestBackupAndCopyBack(t *testing.T) {
	d := fake(t)
	flag(d, "connected")
	n := stock(t, d)
	a, p := newApp("h"), get(t)
	j := doBackup(t, a, p)
	if j.State != "done" || j.NErr != 0 || j.Done != j.Total {
		t.Fatalf("%+v", j)
	}
	if !strings.Contains(calls(d), "tar -cf") {
		t.Error("the quick path was not used")
	}
	dir := filepath.Join(backupRoot(), p.folder())
	checkVault(t, d, dir, n)
	if !fileExists(filepath.Join(dir, "Apps", "com.whatsapp", "base.apk")) {
		t.Error("installer missing")
	}
	// Again: nothing to copy.
	if j = doBackup(t, a, p); !strings.Contains(j.Text, "Copied 0 new") {
		t.Fatalf("%+v", j)
	}
	// Same name, new content: both copies stay.
	put(t, d, "DCIM/Photo.jpg", "a different photo", 1720000000)
	doBackup(t, a, p)
	checkVault(t, d, dir, n)
	if m, _ := filepath.Glob(filepath.Join(dir, "Older versions", "DCIM", "*")); len(m) != 1 {
		t.Fatal("the older photo was lost", m)
	}
	// Wipe the phone's photos, keep one changed file, copy back.
	os.RemoveAll(d + "/sdcard/DCIM")
	put(t, d, "DCIM/con.txt", "newer on phone", 1730000000)
	if err := a.start("c", func(j *Job) (string, error) { return a.copyBack(j, "X", p.folder()) }); err != nil {
		t.Fatal(err)
	}
	if j = wait(t, a); j.State != "done" || j.NErr != 0 {
		t.Fatalf("%+v", j)
	}
	if b, _ := os.ReadFile(d + "/sdcard/DCIM/con.txt"); string(b) != "newer on phone" {
		t.Fatal("copy back replaced a file")
	}
	if b, _ := os.ReadFile(d + "/sdcard/DCIM/it's 50% \"fun\" $HOME.jpg"); len(b) == 0 {
		t.Fatal("odd name not restored")
	}
}

func TestBackupWithoutTarAndWithBadFile(t *testing.T) {
	d := fake(t)
	flag(d, "connected")
	flag(d, "notar")
	flag(d, "flaky")
	n := stock(t, d)
	put(t, d, "DCIM/flaky.jpg", "x", 5)
	a, p := newApp("h"), get(t)
	j := doBackup(t, a, p)
	if j.State != "done" || j.NErr != 1 || !strings.Contains(j.Errors[0], "flaky.jpg") {
		t.Fatalf("%+v", j)
	}
	checkVault(t, d, filepath.Join(backupRoot(), p.folder()), n)
}

func TestMoveToPC(t *testing.T) {
	d := fake(t)
	flag(d, "connected")
	name := "Movies/it's big.mp4"
	put(t, d, name, "movie", 1700000000)
	a, p := newApp("h"), get(t)
	fs, _ := listFiles("X")
	if err := a.start("m", func(j *Job) (string, error) { return a.moveToPC(j, "X", p, fs[0]) }); err != nil {
		t.Fatal(err)
	}
	if j := wait(t, a); j.State != "done" {
		t.Fatalf("%+v", j)
	}
	if fileExists(d+"/sdcard/"+name) || !fileExists(filepath.Join(backupRoot(), p.folder(), "Files", name)) {
		t.Fatal("not moved")
	}
	// A backup copy that differs must keep the phone's file.
	put(t, d, name, "movie", 1700000000)
	os.WriteFile(filepath.Join(backupRoot(), p.folder(), "Files", name), []byte("MOVIE"), 0o644)
	a.start("m", func(j *Job) (string, error) { return a.moveToPC(j, "X", p, fs[0]) })
	if j := wait(t, a); j.State != "failed" || !fileExists(d+"/sdcard/"+name) {
		t.Fatalf("%+v", j)
	}
}

func TestToolbox(t *testing.T) {
	fake(t)
	h, err := health("X", get(t))
	if err != nil || len(h) < 7 {
		t.Fatal(h, err)
	}
	if n, err := clearCaches("X"); err != nil || n != 700000*1024 {
		t.Fatal(n, err)
	}
	if p, err := screenshot("X"); err != nil || !fileExists(p) {
		t.Fatal(p, err)
	}
}

func TestVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"v1.10.0", "1.9.2", true}, {"1.0.0", "1.0.0", false}, {"0.9.9", "1.0.0", false}, {"v2", "1.0.0", false}, {"1.0.x", "0.0.1", false}} {
		if newer(c.a, c.b) != c.want {
			t.Error(c)
		}
	}
}

// The real program updates itself, restarts on the same port and keeps its settings.
func TestSelfUpdate(t *testing.T) {
	dir, cache := t.TempDir(), t.TempDir()
	prog := filepath.Join(dir, "PhoneTidy.exe")
	var next []byte
	sum := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/file" {
			w.Write(next)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"tag_name": "v1.1.0", "assets": []any{map[string]string{"name": "PhoneTidy.exe", "browser_download_url": "http://" + r.Host + "/file", "digest": "sha256:" + sum}}})
	}))
	defer srv.Close()
	build := func(out, v string) {
		if b, err := exec.Command("go", "build", "-ldflags", "-X main.version="+v+" -X main.releaseURL="+srv.URL+"/latest", "-o", out, ".").CombinedOutput(); err != nil {
			t.Fatal(string(b))
		}
	}
	build(filepath.Join(dir, "next"), "1.1.0")
	build(prog, "1.0.0")
	next, _ = os.ReadFile(filepath.Join(dir, "next"))
	sum = strings.Repeat("0", 64) // wrong first
	os.MkdirAll(cache+"/PhoneTidy", 0o755)
	os.WriteFile(cache+"/PhoneTidy/settings.json", []byte(`{"backupDir":"/keep/me"}`), 0o644)
	const host = "127.0.0.1:8793"
	c := exec.Command(prog)
	c.Env = append(os.Environ(), "LOCALAPPDATA="+cache, "PHONETIDY_PORT=8793", "PHONETIDY_NO_BROWSER=1", "XDG_CACHE_HOME="+cache, "PHONETIDY_RESTART=1")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	go c.Wait()
	defer func() {
		if runtime.GOOS == "windows" {
			exec.Command("taskkill", "/F", "/IM", "PhoneTidy.exe").Run()
			time.Sleep(time.Second)
		} else {
			exec.Command("pkill", "-f", prog).Run()
		}
	}()
	post := func(path string) string {
		for range 40 {
			if r, err := http.Get("http://" + host); err == nil {
				b := make([]byte, 1<<17)
				n := 0
				for {
					k, err := r.Body.Read(b[n:])
					if n += k; err != nil {
						break
					}
				}
				r.Body.Close()
				_, tok, _ := strings.Cut(string(b[:n]), `const T="`)
				q, _ := http.NewRequest("POST", "http://"+host+"/api/"+path, strings.NewReader("{}"))
				q.Header.Set("X-Token", tok[:32])
				if r, err := http.DefaultClient.Do(q); err == nil {
					defer r.Body.Close()
					x := make([]byte, 2000)
					n, _ := r.Body.Read(x)
					return string(x[:n])
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatal("the program does not answer")
		return ""
	}
	if s := post("update-check"); !strings.Contains(s, "checksum") {
		t.Fatal("bad checksum accepted: " + s)
	}
	h := sha256.Sum256(next)
	sum = hex.EncodeToString(h[:])
	if s := post("update-check"); !strings.Contains(s, "ok") {
		t.Fatal(s)
	}
	post("restart")
	time.Sleep(2500 * time.Millisecond)
	if s := post("update"); !strings.Contains(s, `"current":"1.1.0"`) {
		t.Fatal(s)
	}
	if s := post("places"); !strings.Contains(s, "/keep/me") {
		t.Fatal("settings lost: " + s)
	}
	if fileExists(prog + ".old") {
		t.Error("old version left behind")
	}
}
