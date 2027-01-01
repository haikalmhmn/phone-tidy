// Phone Tidy: finds an Android phone on the Wi-Fi and shows what is on it.
package main

import (
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

//go:embed ui/index.html
var page string

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

type app struct {
	token, host string

	mu       sync.Mutex
	lastSeen time.Time
	qrName   string
	qrState  string // "", waiting, pairing, paired, failed
	qrError  string
	hw       map[string]string // adb serial to hardware serial
	phones   map[string]*Phone // last reading, by adb serial
	files    map[string][]RFile
	job      *Job
	quit     func() // closes the listener before a restart
}

var codeRe = regexp.MustCompile(`^\d{6}$`)

func main() {
	running := filepath.Join(dataDir(), "running.txt")
	if os.Getenv("PHONETIDY_RESTART") == "" {
		if b, err := os.ReadFile(running); err == nil && alive(string(b)) {
			openBrowser("http://" + string(b)) // already open: show that one
			return
		}
	}
	var l net.Listener
	var err error
	for range 20 { // after an update the old copy may still be closing
		if l, err = net.Listen("tcp", "127.0.0.1:"+os.Getenv("PHONETIDY_PORT")); err == nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	loadList()
	a := newApp(l.Addr().String())
	a.quit = func() { l.Close() }
	writeFile(running, []byte(a.host))
	upd.Current = version
	go cleanOld()
	go refreshList()
	if os.Getenv("PHONETIDY_NO_UPDATE") == "" {
		go updateLoop()
	}
	go func() { // quit a few minutes after the page is closed
		for range time.Tick(20 * time.Second) {
			a.mu.Lock()
			idle, busy := time.Since(a.lastSeen), a.job.running()
			a.mu.Unlock()
			if idle > 5*time.Minute && !busy {
				os.Exit(0)
			}
		}
	}()
	fmt.Println("http://" + a.host)
	if os.Getenv("PHONETIDY_NO_BROWSER") == "" {
		openBrowser("http://" + a.host)
	}
	http.Serve(l, a.routes())
	select {} // the listener only closes for a restart, which ends the process itself
}

func alive(host string) bool {
	if !regexp.MustCompile(`^127\.0\.0\.1:\d+$`).MatchString(host) {
		return false
	}
	r, err := (&http.Client{Timeout: time.Second}).Get("http://" + host + "/ping")
	if err != nil {
		return false
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(r.Body, 100))
	return string(b) == "phonetidy"
}

func newApp(host string) *app {
	return &app{token: randHex(16), host: host, lastSeen: time.Now(), hw: map[string]string{},
		phones: map[string]*Phone{}, files: map[string][]RFile{}}
}

func (a *app) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprint(w, strings.Replace(page, "{{TOKEN}}", a.token, 1))
	})
	m.HandleFunc("GET /ping", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "phonetidy") })
	m.HandleFunc("POST /upload", a.upload)
	api := func(path string, f func(map[string]string) (any, error)) {
		m.HandleFunc("POST /api/"+path, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Token") != a.token {
				http.Error(w, "forbidden", 403)
				return
			}
			in := map[string]string{}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
				http.Error(w, "bad request", 400)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			v, err := f(in)
			if err != nil {
				w.WriteHeader(422)
				v = map[string]string{"error": err.Error()}
			}
			json.NewEncoder(w).Encode(v)
		})
	}
	ok := map[string]bool{"ok": true}
	api("state", func(map[string]string) (any, error) { return a.state() })
	api("install", func(map[string]string) (any, error) { return ok, installADB() })
	api("qr", func(map[string]string) (any, error) { return a.startQR() })
	api("qr-stop", func(map[string]string) (any, error) {
		a.mu.Lock()
		a.qrName, a.qrState = "", ""
		a.mu.Unlock()
		return ok, nil
	})
	api("pair", func(in map[string]string) (any, error) {
		addr, code := strings.TrimSpace(in["addr"]), strings.ReplaceAll(in["code"], " ", "")
		if !validAddr(addr) {
			return nil, errors.New("the address should look like 192.168.1.20:41234")
		}
		if !codeRe.MatchString(code) {
			return nil, errors.New("the pairing code is 6 digits")
		}
		if err := pair(addr, code); err != nil {
			return nil, err
		}
		a.connectAfterPair(addr)
		return ok, nil
	})
	api("connect", func(in map[string]string) (any, error) {
		addr := strings.TrimSpace(in["addr"])
		if !validAddr(addr) {
			return nil, errors.New("the address should look like 192.168.1.20:41234")
		}
		return ok, connect(addr)
	})
	api("usb-to-wifi", func(in map[string]string) (any, error) {
		if err := a.known(in["serial"]); err != nil {
			return nil, err
		}
		return ok, usbToWifi(in["serial"])
	})
	a.more(api)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != a.host { // stops other websites reaching this server by DNS tricks
			http.Error(w, "forbidden", 403)
			return
		}
		a.mu.Lock()
		a.lastSeen = time.Now()
		a.mu.Unlock()
		m.ServeHTTP(w, r)
	})
}

// known refuses any serial adb does not list as ready.
func (a *app) known(serial string) error {
	out, err := adb(10*time.Second, "devices", "-l")
	if err != nil {
		return err
	}
	for _, d := range parseDevices(out) {
		if d.Serial == serial && d.State == "device" {
			return nil
		}
	}
	return errors.New("the phone is no longer connected")
}

type state struct {
	ADB     bool      `json:"adb"`
	Devices []Device  `json:"devices"`
	Found   []Service `json:"found"`
	QR      string    `json:"qr"`
	QRError string    `json:"qrError"`
	Warning string    `json:"warning"`
}

func (a *app) state() (any, error) {
	s := state{Devices: []Device{}, Found: []Service{}}
	if findADB() == "" {
		return s, nil
	}
	s.ADB = true
	out, err := adb(20*time.Second, "devices", "-l")
	if err != nil {
		return nil, err
	}
	s.Devices = a.dedupe(parseDevices(out))
	if out, err = adb(10*time.Second, "mdns", "services"); err != nil {
		s.Warning = "Searching the Wi-Fi failed: " + err.Error()
	} else {
		for _, f := range parseMDNS(out) {
			if f.Kind == "connect" && !connected(s.Devices, f) {
				s.Found = append(s.Found, f)
			}
		}
	}
	a.mu.Lock()
	s.QR, s.QRError = a.qrState, a.qrError
	a.mu.Unlock()
	return s, nil
}

func connected(ds []Device, f Service) bool {
	for _, d := range ds {
		if d.State == "device" && (d.Serial == f.Addr || strings.HasPrefix(d.Serial, f.Name+".") ||
			d.HW != "" && strings.HasPrefix(f.Name, "adb-"+d.HW+"-")) {
			return true
		}
	}
	return false
}

// dedupe hides the second entry when one phone is connected twice, preferring Wi-Fi.
func (a *app) dedupe(ds []Device) []Device {
	res := []Device{}
	at := map[string]int{}
	for _, d := range ds {
		if d.State == "device" {
			a.mu.Lock()
			d.HW = a.hw[d.Serial]
			a.mu.Unlock()
			if d.HW == "" {
				d.HW = prop(d.Serial, "ro.serialno")
				a.mu.Lock()
				a.hw[d.Serial] = d.HW
				a.mu.Unlock()
			}
			if i, ok := at[d.HW]; ok && d.HW != "" {
				if res[i].USB && !d.USB {
					res[i] = d
				}
				continue
			}
			at[d.HW] = len(res)
		}
		res = append(res, d)
	}
	return res
}

// startQR shows a code in the format Android's "Pair device with QR code" reads. The phone then
// announces a pairing service under our name, and we pair with the password from the code.
func (a *app) startQR() (any, error) {
	name, pass := "phonetidy-"+randHex(4), randHex(6)
	png, err := qrcode.Encode("WIFI:T:ADB;S:"+name+";P:"+pass+";;", qrcode.Medium, 480)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.qrName, a.qrState, a.qrError = name, "waiting", ""
	a.mu.Unlock()
	go a.waitQR(name, pass)
	return map[string]string{"png": "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)}, nil
}

func (a *app) setQR(name, st, msg string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.qrName != name {
		return false // a newer code replaced this one
	}
	a.qrState, a.qrError = st, msg
	return true
}

func (a *app) waitQR(name, pass string) {
	for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		if !a.setQR(name, "waiting", "") {
			return
		}
		out, err := adb(10*time.Second, "mdns", "services")
		if err != nil {
			continue
		}
		for _, s := range parseMDNS(out) {
			if s.Kind == "pairing" && s.Name == name {
				a.setQR(name, "pairing", "")
				if err := pair(s.Addr, pass); err != nil {
					a.setQR(name, "failed", err.Error())
					return
				}
				a.connectAfterPair(s.Addr)
				a.setQR(name, "paired", "")
				return
			}
		}
	}
	a.setQR(name, "failed", "No phone scanned the code in 3 minutes.")
}

// connectAfterPair: adb usually connects by itself once paired. This helps when it doesn't.
func (a *app) connectAfterPair(pairAddr string) {
	host := pairAddr[:strings.LastIndex(pairAddr, ":")+1]
	for i := 0; i < 6; i++ {
		time.Sleep(time.Second)
		out, err := adb(10*time.Second, "mdns", "services")
		if err != nil {
			continue
		}
		dev, _ := adb(10*time.Second, "devices", "-l")
		for _, s := range parseMDNS(out) {
			if s.Kind == "connect" && strings.HasPrefix(s.Addr, host) {
				if connected(parseDevices(dev), s) || connect(s.Addr) == nil {
					return
				}
			}
		}
	}
}

var ipRe = regexp.MustCompile(`inet (\d+\.\d+\.\d+\.\d+)`)

// usbToWifi is for Android 10 and older, which have no Wireless debugging menu.
func usbToWifi(serial string) error {
	out, err := shell(serial, "ip -f inet addr show wlan0")
	if err != nil {
		return err
	}
	m := ipRe.FindStringSubmatch(out)
	if m == nil {
		return errors.New("the phone is not on Wi-Fi")
	}
	if _, err := adb(15*time.Second, "-s", serial, "tcpip", "5555"); err != nil {
		return err
	}
	for i := 0; i < 6; i++ {
		time.Sleep(time.Second)
		if err = connect(m[1] + ":5555"); err == nil {
			return nil
		}
	}
	return err
}
