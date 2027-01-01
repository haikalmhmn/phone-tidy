package main

import (
	"archive/tar"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// RFile is a file in the phone's shared storage. Path is relative to /sdcard.
type RFile struct {
	Path  string
	Size  int64
	MTime int64
}

type saved struct {
	Local string `json:"local"` // relative to the backup folder, with forward slashes
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"`
}

// manifest says which phone file each backup file came from.
type manifest struct {
	Phone   string           `json:"phone"`
	Updated time.Time        `json:"updated"`
	Files   map[string]saved `json:"files"`
}

const sdcard = "/sdcard/"

const listCmd = `cd /sdcard/ && find . \( -path ./Android/data -o -path ./Android/obb -o -name .thumbnails -o -name .trashed \) -prune -o -type f -exec stat -c '%s %Y %n' {} + 2>/dev/null; echo END`

func listFiles(serial string) ([]RFile, error) {
	out, err := adb(5*time.Minute, "-s", serial, "shell", listCmd)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(strings.TrimSpace(out), "END") {
		return nil, errText("the phone stopped while listing its files")
	}
	res := []RFile{}
	for _, l := range strings.Split(out, "\n") {
		f := strings.SplitN(l, " ", 3)
		if len(f) != 3 || !strings.HasPrefix(f[2], "./") {
			continue
		}
		size, e1 := strconv.ParseInt(f[0], 10, 64)
		mt, e2 := strconv.ParseInt(f[1], 10, 64)
		if e1 == nil && e2 == nil {
			res = append(res, RFile{f[2][2:], size, mt})
		}
	}
	sort.Slice(res, func(i, j int) bool { return res[i].Path < res[j].Path })
	return res, nil
}

var groups = []struct {
	ID, Name string
	Dirs     []string
}{
	{"photos", "Photos and videos", []string{"DCIM", "Pictures", "Movies"}},
	{"docs", "Documents and downloads", []string{"Documents", "Download"}},
	{"audio", "Music and recordings", []string{"Music", "Recordings", "Podcasts", "Audiobooks", "Ringtones", "Voice Recorder", "Sounds"}},
	{"media", "Chat and app media (WhatsApp, Telegram and others)", []string{"Android", "WhatsApp", "Telegram"}},
	{"other", "Everything else in storage", nil},
}

func groupOf(p string) string {
	top, _, _ := strings.Cut(p, "/")
	for _, g := range groups {
		for _, d := range g.Dirs {
			if strings.EqualFold(top, d) {
				return g.ID
			}
		}
	}
	return "other"
}

var (
	badChars = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]`)
	reserved = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com\d|lpt\d)(\.|$)`)
)

// safeName turns one phone file name into one that Windows accepts.
func safeName(s string) string {
	s = strings.TrimRight(badChars.ReplaceAllString(s, "_"), ". ")
	if s == "" || reserved.MatchString(s) {
		s = "_" + s
	}
	return s
}

func safePath(p string) string {
	seg := strings.Split(p, "/")
	for i := range seg {
		seg[i] = safeName(seg[i])
	}
	return strings.Join(seg, "/")
}

// vault is one phone's backup folder.
type vault struct {
	dir  string
	man  manifest
	used map[string]bool // lower-case local names, because Windows ignores case
}

func openVault(dir, phone string) (*vault, error) {
	v := &vault{dir: dir, man: manifest{Phone: phone}, used: map[string]bool{}}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if err := readJSON(filepath.Join(dir, "backup.json"), &v.man); err != nil {
		return nil, fmt.Errorf("the backup's list of files is damaged: %w", err)
	}
	if v.man.Files == nil {
		v.man.Files = map[string]saved{}
	}
	for _, s := range v.man.Files {
		v.used[strings.ToLower(s.Local)] = true
	}
	return v, nil
}

func (v *vault) save() error {
	v.man.Updated = time.Now()
	return writeJSON(filepath.Join(v.dir, "backup.json"), v.man)
}

func (v *vault) abs(local string) string { return filepath.Join(v.dir, filepath.FromSlash(local)) }

func (v *vault) has(f RFile) bool {
	s, ok := v.man.Files[f.Path]
	if !ok || s.Size != f.Size || s.MTime != f.MTime {
		return false
	}
	st, err := os.Stat(v.abs(s.Local))
	return err == nil && st.Size() == f.Size
}

// accept moves a finished temporary file into place. It never overwrites: an older, different copy of the
// same file is kept under "Older versions".
func (v *vault) accept(f RFile, tmp string) error {
	local := "Files/" + safePath(f.Path)
	if s, ok := v.man.Files[f.Path]; ok {
		local = s.Local
		if _, err := os.Stat(v.abs(local)); err == nil {
			old := v.abs("Older versions/" + strings.TrimPrefix(local, "Files/"))
			ext := filepath.Ext(old)
			old = fmt.Sprintf("%s (%d-%s)%s", strings.TrimSuffix(old, ext), s.MTime, randHex(2), ext)
			if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
				return err
			}
			if err := os.Rename(v.abs(local), old); err != nil {
				return err
			}
		}
	} else {
		base, ext := strings.TrimSuffix(local, filepath.Ext(local)), filepath.Ext(local)
		for i := 2; ; i++ {
			_, err := os.Stat(v.abs(local))
			if !v.used[strings.ToLower(local)] && os.IsNotExist(err) {
				break
			}
			local = fmt.Sprintf("%s (%d)%s", base, i, ext)
		}
	}
	dst := v.abs(local)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	os.Chtimes(dst, time.Now(), time.Unix(f.MTime, 0))
	v.used[strings.ToLower(local)] = true
	v.man.Files[f.Path] = saved{local, f.Size, f.MTime}
	return nil
}

func (v *vault) temp() string { return filepath.Join(v.dir, ".incoming-"+randHex(6)) }

func (v *vault) pull(ctx context.Context, serial string, f RFile) error {
	tmp := v.temp()
	defer os.Remove(tmp)
	// Allow for slow Wi-Fi: 2 minutes plus 1 second for every 200 KB.
	out, err := adbCtx(ctx, 2*time.Minute+time.Duration(f.Size/200_000)*time.Second, "-s", serial, "pull", sdcard+f.Path, tmp)
	if err != nil {
		return err
	}
	if st, err := os.Stat(tmp); err != nil {
		return errors.New(firstLine(out, "nothing arrived"))
	} else if st.Size() != f.Size {
		return errText("it changed or was cut off while copying")
	}
	return v.accept(f, tmp)
}

type countReader struct {
	r    io.Reader
	n    *atomic.Int64
	last *atomic.Int64
}

func (c countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	c.last.Store(time.Now().UnixNano())
	return n, err
}

// stream copies a whole folder in one go, which is far quicker than file by file. Anything it misses is
// picked up by pull afterwards, so errors here are not fatal.
func (v *vault) stream(j *Job, serial, top string, want map[string]RFile) {
	ctx, cancel := context.WithCancel(j.ctx)
	defer cancel()
	c := exec.CommandContext(ctx, findADB(), "-s", serial, "exec-out", "cd /sdcard/ && tar -cf - "+quote(top)+" 2>/dev/null")
	hideWindow(c)
	c.WaitDelay = 2 * time.Second
	pipe, err := c.StdoutPipe()
	if err != nil || c.Start() != nil {
		return
	}
	defer c.Wait()
	defer cancel()
	var last, skip atomic.Int64
	last.Store(time.Now().UnixNano())
	go func() { // stop a stalled copy
		for t := time.NewTicker(5 * time.Second); ; {
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
				if time.Since(time.Unix(0, last.Load())) > time.Minute {
					cancel()
				}
			}
		}
	}()
	tr := tar.NewReader(countReader{pipe, &skip, &last})
	for {
		h, err := tr.Next()
		if err != nil {
			return
		}
		p := strings.TrimPrefix(h.Name, "./")
		f, ok := want[p]
		if !ok || h.Typeflag != tar.TypeReg || h.Size != f.Size {
			continue
		}
		j.say(p)
		tmp := v.temp()
		w, err := os.Create(tmp)
		if err != nil {
			return
		}
		n, err := io.Copy(w, countReader{tr, &j.done, &last})
		if e := w.Close(); err == nil {
			err = e
		}
		if err == nil && n == f.Size {
			err = v.accept(f, tmp)
		} else if err == nil {
			err = io.ErrUnexpectedEOF
		}
		if err != nil {
			os.Remove(tmp)
			j.done.Add(-n)
			return
		}
		delete(want, p)
	}
}

func (a *app) backup(j *Job, serial string, p *Phone, picks map[string]bool) (string, error) {
	v, err := openVault(filepath.Join(backupRoot(), p.folder()), p.Name())
	if err != nil {
		return "", err
	}
	leftovers, _ := filepath.Glob(filepath.Join(v.dir, ".incoming-*"))
	for _, l := range leftovers {
		os.Remove(l)
	}
	j.say("Listing the files on the phone")
	all, err := listFiles(serial)
	if err != nil {
		return "", err
	}
	tops := map[string]map[string]RFile{}
	topBytes := map[string]int64{}
	var need int64
	count, already := 0, 0
	for _, f := range all {
		if !picks[groupOf(f.Path)] {
			continue
		}
		top, _, sub := strings.Cut(f.Path, "/")
		if !sub {
			top = "" // loose files in the root
		} else if top == "Android" {
			top = "Android/media"
			if !strings.HasPrefix(f.Path, "Android/media/") {
				top = ""
			}
		}
		topBytes[top] += f.Size
		if v.has(f) {
			already++
			continue
		}
		if tops[top] == nil {
			tops[top] = map[string]RFile{}
		}
		tops[top][f.Path] = f
		need += f.Size
		count++
	}
	if free, ok := freeSpace(v.dir); ok && free < need+500<<20 {
		return "", fmt.Errorf("not enough room on this computer: the backup needs %s and %s is free", human(need), human(free))
	}
	j.total.Store(need)
	defer v.save()
	names := []string{}
	for t := range tops {
		names = append(names, t)
	}
	sort.Strings(names)
	for _, t := range names {
		want := tops[t]
		var bytes int64
		for _, f := range want {
			bytes += f.Size
		}
		if t != "" && len(want) > 20 && bytes > topBytes[t]/3 {
			v.stream(j, serial, t, want)
			v.save()
		}
		left := []string{}
		for p := range want {
			left = append(left, p)
		}
		sort.Strings(left)
		for i, p := range left {
			if j.ctx.Err() != nil {
				return "", j.ctx.Err()
			}
			j.say(p)
			if err := v.pull(j.ctx, serial, want[p]); err != nil {
				j.fail(p + ": " + err.Error())
				if a.known(serial) != nil {
					return "", errText("The phone disconnected. Reconnect it and back up again to carry on from here.")
				}
				count--
			} else {
				j.done.Add(want[p].Size)
			}
			if i%100 == 99 {
				v.save()
			}
		}
	}
	apps := 0
	if picks["apps"] {
		for _, x := range p.Apps {
			if x.System || x.State == "removed" {
				continue
			}
			if j.ctx.Err() != nil {
				return "", j.ctx.Err()
			}
			j.say("App installer: " + x.Pkg)
			if err := v.saveApp(serial, p.User, x.Pkg); err != nil {
				j.fail(x.Pkg + ": " + err.Error())
			} else {
				apps++
			}
		}
	}
	if err := writeJSON(filepath.Join(v.dir, "app-list.json"), p.Apps); err != nil {
		return "", err
	}
	if err := v.save(); err != nil {
		return "", err
	}
	msg := fmt.Sprintf("Copied %d new files (%d were already backed up)", count, already)
	if picks["apps"] {
		msg += fmt.Sprintf(" and %d app installers", apps)
	}
	return msg + ".", nil
}

func (v *vault) saveApp(serial, user, pkg string) error {
	paths, err := apkPaths(serial, user, pkg)
	if err != nil {
		return err
	}
	tmp, dst := v.temp(), filepath.Join(v.dir, "Apps", pkg)
	defer os.RemoveAll(tmp)
	if _, err := pullAPKs(serial, paths, tmp); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// copyBack puts backed-up files that are missing from the phone back. It never replaces a file there.
func (a *app) copyBack(j *Job, serial, folder string) (string, error) {
	dir := filepath.Join(backupRoot(), safeName(folder))
	if _, err := os.Stat(filepath.Join(dir, "backup.json")); err != nil {
		return "", errText("that backup was not found")
	}
	v, err := openVault(dir, "")
	if err != nil {
		return "", err
	}
	j.say("Listing the files on the phone")
	all, err := listFiles(serial)
	if err != nil {
		return "", err
	}
	on := map[string]bool{}
	for _, f := range all {
		on[strings.ToLower(f.Path)] = true // shared storage ignores case
	}
	todo := []string{}
	for p, s := range v.man.Files {
		if !on[strings.ToLower(p)] {
			todo = append(todo, p)
			j.total.Add(s.Size)
		}
	}
	sort.Strings(todo)
	n := 0
	for _, p := range todo {
		if j.ctx.Err() != nil {
			return "", j.ctx.Err()
		}
		s := v.man.Files[p]
		j.say(p)
		src := v.abs(s.Local)
		if !filepath.IsLocal(filepath.FromSlash(s.Local)) || strings.Contains("/"+p+"/", "/../") {
			j.fail(p + ": unexpected path")
			continue
		}
		if st, err := os.Stat(src); err != nil || st.Size() != s.Size {
			j.fail(p + ": the backup copy is missing or changed")
			continue
		}
		if _, err := adbCtx(j.ctx, 2*time.Minute+time.Duration(s.Size/200_000)*time.Second, "-s", serial, "push", src, sdcard+p); err != nil {
			j.fail(p + ": " + err.Error())
			if a.known(serial) != nil {
				return "", errText("The phone disconnected. Reconnect it and run this again to carry on.")
			}
			continue
		}
		j.done.Add(s.Size)
		n++
	}
	return fmt.Sprintf("Copied %d missing files back. Photos may only show in the gallery after the phone restarts.", n), nil
}

// moveToPC copies one big file, proves the copy is identical, then deletes it from the phone.
func (a *app) moveToPC(j *Job, serial string, p *Phone, f RFile) (string, error) {
	v, err := openVault(filepath.Join(backupRoot(), p.folder()), p.Name())
	if err != nil {
		return "", err
	}
	if free, ok := freeSpace(v.dir); ok && free < f.Size+500<<20 {
		return "", errText("not enough room on this computer")
	}
	j.say("Copying " + f.Path)
	if !v.has(f) {
		if err := v.pull(j.ctx, serial, f); err != nil {
			return "", fmt.Errorf("the phone's copy was kept, because copying failed: %w", err)
		}
		if err := v.save(); err != nil {
			return "", err
		}
	}
	j.say("Checking the copy")
	local := v.abs(v.man.Files[f.Path].Local)
	same := false
	for _, x := range []struct {
		cmd string
		h   hash.Hash
	}{{"sha256sum ", sha256.New()}, {"sha1sum ", sha1.New()}} { // Android 7 and older lack the first
		out, err := adbCtx(j.ctx, 10*time.Minute, "-s", serial, "shell", x.cmd+quote(sdcard+f.Path))
		if err != nil {
			continue
		}
		sum, err := fileSum(local, x.h)
		if err != nil {
			return "", err
		}
		same = strings.HasPrefix(strings.TrimPrefix(strings.TrimSpace(out), `\`), sum)
		break
	}
	if !same {
		return "", errText("the phone's copy was kept, because the two copies could not be proven identical")
	}
	if _, err := shell(serial, "rm "+quote(sdcard+f.Path)); err != nil {
		return "", fmt.Errorf("the file is on this computer, but the phone did not delete its copy: %w", err)
	}
	return "Moved to " + local, nil
}

func fileSum(p string, h hash.Hash) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func human(n int64) string {
	if n >= 1e9 {
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	}
	return fmt.Sprintf("%.0f MB", float64(n)/1e6)
}

func listBackups() []string {
	res := []string{}
	m, _ := filepath.Glob(filepath.Join(escapeGlob(backupRoot()), "*", "backup.json"))
	for _, x := range m {
		res = append(res, filepath.Base(filepath.Dir(x)))
	}
	return res
}

func escapeGlob(s string) string {
	if os.PathSeparator == '\\' {
		return s // Windows globs have no escape, and [ is rare in folder names
	}
	return regexp.MustCompile(`[*?\[\\]`).ReplaceAllString(s, `\$0`)
}
