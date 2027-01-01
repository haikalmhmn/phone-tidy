package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestRealAndroid runs against a real Android system. It changes apps and files, so point it only at an
// emulator: PHONETIDY_REAL=emulator-5554 go test -run RealAndroid -v
func TestRealAndroid(t *testing.T) {
	serial := os.Getenv("PHONETIDY_REAL")
	if serial == "" {
		t.Skip("no emulator")
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	loadList()
	a := newApp("h")
	read := func() *Phone {
		t.Helper()
		p, err := readPhone(serial)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := read()
	levels := map[string]int{}
	for _, x := range p.Apps {
		levels[x.Level]++
	}
	t.Logf("%s, Android %s (SDK %d), patch %q, %s free of %s, memory %s, battery %d, sizes %v, %d apps %v, warnings %q",
		p.Name(), p.Android, p.SDK, p.Patch, human(p.Free), human(p.Total), human(p.RAM), p.Battery, p.HasSizes, len(p.Apps), levels, p.Warnings)
	r := readRoles(serial)
	t.Logf("in use: %v, certain %v", r.Of, r.Certain)
	if len(p.Apps) < 50 || p.Total == 0 || p.RAM == 0 || p.Battery < 0 {
		t.Error("the reading is incomplete")
	}
	if p.app("com.android.systemui").Level != levelNever {
		t.Error("system UI is not protected")
	}

	acts := []string{"off"}
	if p.SDK >= 26 {
		acts = append(acts, "remove")
	}
	tried := 0
	for _, x := range p.Apps {
		if !x.System || x.State != "on" || x.Level != levelSafe && x.Level != levelCheck {
			continue
		}
		if tried++; tried > 3 {
			break
		}
		for _, act := range acts {
			if err := p.change(serial, x.Pkg, act, false); err != nil {
				t.Errorf("%s %s: %v", act, x.Pkg, err)
				continue
			}
			mid := read().app(x.Pkg).State
			if err := p.bringBack(serial, x.Pkg); err != nil {
				t.Errorf("undo %s %s: %v", act, x.Pkg, err)
			}
			t.Logf("%s %s: %s, then %s", act, x.Pkg, mid, read().app(x.Pkg).State)
			if mid == "on" || read().app(x.Pkg).State != "on" {
				t.Error("wrong state")
			}
		}
	}
	if tried == 0 {
		t.Error("no app to try")
	}

	if apk := os.Getenv("PHONETIDY_APK"); apk != "" { // an app the person installed
		if out, err := installFiles(serial, "", []string{apk}); err != nil {
			t.Fatal(out, err)
		}
		p = read()
		for _, x := range p.Apps {
			if x.System || x.Pkg != os.Getenv("PHONETIDY_APK_ID") {
				continue
			}
			if err := p.change(serial, x.Pkg, "remove", false); err != nil {
				t.Fatal(err)
			}
			if s := read().app(x.Pkg).State; s != "" {
				t.Error("still there: " + s)
			}
			if err := p.bringBack(serial, x.Pkg); err != nil {
				t.Fatal(err)
			}
			t.Logf("removed %s and reinstalled it from the saved copy: %s", x.Pkg, read().app(x.Pkg).State)
		}
	}

	src := t.TempDir()
	names := []string{"DCIM/it's $HOME.jpg", "DCIM/cuti 北京 🏖.jpg", "Download/plain file.pdf"}
	for i := range 30 {
		names = append(names, "DCIM/Camera/IMG_"+string(rune('a'+i%26))+randHex(2)+".jpg")
	}
	for _, n := range names {
		f := filepath.Join(src, "f")
		os.WriteFile(f, []byte("content of "+n), 0o644)
		if out, err := adb(time.Minute, "-s", serial, "push", f, sdcard+n); err != nil {
			t.Fatal(out, err)
		}
	}
	job := func(f func(*Job) (string, error)) {
		t.Helper()
		if err := a.start("x", f); err != nil {
			t.Fatal(err)
		}
		for a.busy() {
			time.Sleep(100 * time.Millisecond)
		}
		v := a.job.view()
		t.Logf("%s: %s (%d of %d bytes) %q", v.State, v.Text, v.Done, v.Total, v.Errors)
		if v.State != "done" || v.NErr > 0 {
			t.Error("failed")
		}
	}
	job(func(j *Job) (string, error) {
		return a.backup(j, serial, p, map[string]bool{"photos": true, "docs": true, "apps": true})
	})
	v, err := openVault(filepath.Join(backupRoot(), p.folder()), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if b, _ := os.ReadFile(v.abs(v.man.Files[n].Local)); string(b) != "content of "+n {
			t.Errorf("%s was not backed up", n)
		}
	}
	job(func(j *Job) (string, error) { return a.moveToPC(j, serial, p, find(t, serial, names[0])) })
	if out, err := shell(serial, "rm "+quote(sdcard+names[1])); err != nil {
		t.Fatal(out, err)
	}
	job(func(j *Job) (string, error) { return a.copyBack(j, serial, p.folder()) })
	find(t, serial, names[0])
	find(t, serial, names[1])

	h, err := health(serial, p)
	t.Logf("health %+v %v", h, err)
	if len(h) < 4 {
		t.Error("the health report is thin")
	}
	n, err := clearCaches(serial)
	t.Log("caches", n, err)
	if err != nil && (p.SDK >= 26 || err != errNoCaches) {
		t.Error(err)
	}
	if s, err := screenshot(serial); err != nil {
		t.Error(s, err)
	}
}

func find(t *testing.T, serial, name string) RFile {
	t.Helper()
	fs, err := listFiles(serial)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fs {
		if f.Path == name {
			return f
		}
	}
	t.Fatalf("%s is not on the phone", name)
	return RFile{}
}
