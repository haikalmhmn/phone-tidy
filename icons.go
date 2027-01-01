package main

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/binary"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// The phone draws its own icons: a tiny helper (source in phoneside/) is copied over, run once and deleted.
//
//go:embed phoneside/icons.jar
var iconsJar []byte

// Face is how a person recognises an app.
type Face struct {
	Pkg    string `json:"pkg"`
	Label  string `json:"label"`
	Drawer bool   `json:"drawer"`
	PNG    []byte `json:"png"`
}

// faces collects the icons of one phone while they arrive.
type faces struct {
	mu    sync.Mutex
	all   []Face
	done  bool
	err   string
	start time.Time
}

func (f *faces) add(x Face) { f.mu.Lock(); f.all = append(f.all, x); f.mu.Unlock() }

// from returns what arrived after the first n, in portions so the page stays quick.
func (f *faces) from(n int) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	n = max(0, min(n, len(f.all)))
	end := min(len(f.all), n+150)
	return map[string]any{"faces": append([]Face{}, f.all[n:end]...), "next": end, "done": f.done && end == len(f.all), "error": f.err}
}

func facesPath(id string) string {
	return filepath.Join(dataDir(), "phones", safeName(id), "icons.json")
}

// loadFaces starts reading the icons, or continues with a reading already under way.
func (a *app) loadFaces(serial, id string) *faces {
	a.mu.Lock()
	defer a.mu.Unlock()
	if f := a.icons[id]; f != nil {
		f.mu.Lock()
		fresh := !f.done || f.err == "" && time.Since(f.start) < 10*time.Minute
		f.mu.Unlock()
		if fresh {
			return f
		}
	}
	f := &faces{start: time.Now()}
	a.icons[id] = f
	go func() {
		err := readFaces(serial, f.add)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.done = true
		if err == nil {
			writeJSON(facesPath(id), f.all)
			return
		}
		f.err = err.Error()
		var old []Face // better last time's icons than none
		if readJSON(facesPath(id), &old) == nil {
			have := map[string]bool{}
			for _, x := range f.all {
				have[x.Pkg] = true
			}
			for _, x := range old {
				if !have[x.Pkg] {
					f.all = append(f.all, x)
				}
			}
		}
	}()
	return f
}

func readFaces(serial string, add func(Face)) error {
	tmp := filepath.Join(dataDir(), "icons.jar")
	if err := writeFile(tmp, iconsJar); err != nil {
		return err
	}
	dst := "/data/local/tmp/phonetidy-" + randHex(4) + ".jar"
	if _, err := adb(time.Minute, "-s", serial, "push", tmp, dst); err != nil {
		return err
	}
	defer adb(10*time.Second, "-s", serial, "shell", "rm -f "+dst)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, findADB(), "-s", serial, "exec-out", "CLASSPATH="+dst+" app_process / Icons 2>/dev/null")
	hideWindow(c)
	c.WaitDelay = 2 * time.Second
	pipe, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err := c.Start(); err != nil {
		return err
	}
	defer c.Wait()
	defer cancel()
	return parseFaces(pipe, add)
}

const errEnd = errText("end") // the helper finished properly

var errFaces = errText("this phone did not hand over its icons")

func parseFaces(r io.Reader, add func(Face)) error {
	b := bufio.NewReaderSize(r, 1<<16)
	magic := make([]byte, 8)
	if _, err := io.ReadFull(b, magic); err != nil || string(magic) != "PTICONS1" {
		return errFaces
	}
	block := func(limit int32) ([]byte, error) {
		var n int32
		if err := binary.Read(b, binary.BigEndian, &n); err != nil {
			return nil, err
		}
		if n == -1 {
			return nil, errEnd
		}
		if n < 0 || n > limit {
			return nil, errFaces
		}
		x := make([]byte, n)
		_, err := io.ReadFull(b, x)
		return x, err
	}
	cut := func(err error) error {
		if errors.Is(err, errFaces) {
			return err
		}
		return errText("the phone stopped while sending its icons")
	}
	for {
		pkg, err := block(1000)
		if err == errEnd {
			return nil
		}
		if err != nil {
			return cut(err)
		}
		label, err := block(4000)
		if err != nil {
			return cut(err)
		}
		drawer, err := b.ReadByte()
		if err != nil {
			return cut(err)
		}
		png, err := block(1 << 20)
		if err != nil {
			return cut(err)
		}
		if pkgRe.Match(pkg) {
			add(Face{string(pkg), string(label), drawer == 1, png})
		}
	}
}
