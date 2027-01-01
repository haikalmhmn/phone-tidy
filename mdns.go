package main

import (
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/ipv4"
)

// adb finds phones by listening on port 5353, which fails when a firewall blocks adb or when the computer has
// several network adapters. This asks on every adapter and takes the answer on a private port instead. Windows
// lets answers to a program's own question through.

var mdnsKinds = map[string]string{"_adb-tls-pairing._tcp.local.": "pairing", "_adb-tls-connect._tcp.local.": "connect"}

var mdnsAddr = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}

// Adapter is one network the computer is on.
type Adapter struct {
	iface net.Interface
	Name  string
	Net   *net.IPNet
}

func adapters() []Adapter {
	res := []Adapter{}
	is, _ := net.Interfaces()
	for _, i := range is {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		as, _ := i.Addrs()
		for _, x := range as {
			if n, ok := x.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLinkLocalUnicast() {
				res = append(res, Adapter{i, i.Name, n})
			}
		}
	}
	return res
}

func askWiFi(wait time.Duration) []Service {
	var mu sync.Mutex
	var wg sync.WaitGroup
	res := []Service{}
	for _, ad := range adapters() {
		if ad.iface.Flags&net.FlagMulticast == 0 {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ad.Net.IP})
			if err != nil {
				return
			}
			defer c.Close()
			p := ipv4.NewPacketConn(c)
			p.SetMulticastInterface(&ad.iface)
			p.SetMulticastTTL(255)
			got := ask(c, mdnsAddr, wait)
			mu.Lock()
			res = append(res, got...)
			mu.Unlock()
		}()
	}
	wg.Wait()
	return res
}

func question(name string, t dnsmessage.Type) []byte {
	n, err := dnsmessage.NewName(name)
	if err != nil {
		return nil
	}
	m := dnsmessage.Message{Questions: []dnsmessage.Question{{Name: n, Type: t, Class: dnsmessage.ClassINET | 1<<15}}}
	b, _ := m.Pack()
	return b
}

// ask sends the questions to dst and collects answers until wait is over. The address is taken from where the
// answer came from, which is by definition one this computer can hear.
func ask(c *net.UDPConn, dst *net.UDPAddr, wait time.Duration) []Service {
	send := func() {
		for k := range mdnsKinds {
			c.WriteToUDP(question(k, dnsmessage.TypePTR), dst)
		}
	}
	send()
	end, again := time.Now().Add(wait), time.Now().Add(wait/2)
	found, asked := map[string]Service{}, map[string]bool{}
	buf := make([]byte, 9000)
	for time.Now().Before(end) {
		if !again.IsZero() && time.Now().After(again) { // Wi-Fi drops such messages easily
			send()
			again = time.Time{}
		}
		c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		n, from, err := c.ReadFromUDP(buf)
		if err != nil {
			continue
		}
		var m dnsmessage.Message
		if m.Unpack(buf[:n]) != nil || !m.Header.Response {
			continue
		}
		for _, r := range append(m.Answers, m.Additionals...) {
			switch b := r.Body.(type) {
			case *dnsmessage.PTRResource:
				full := b.PTR.String()
				if mdnsKinds[strings.ToLower(r.Header.Name.String())] != "" && !asked[full] {
					asked[full] = true
					c.WriteToUDP(question(full, dnsmessage.TypeSRV), dst) // in case the port was left out
				}
			case *dnsmessage.SRVResource:
				full := r.Header.Name.String()
				for k, kind := range mdnsKinds {
					if name, ok := strings.CutSuffix(full, "."+k); ok {
						found[full] = Service{name, kind, net.JoinHostPort(from.IP.String(), strconv.Itoa(int(b.Port)))}
					}
				}
			}
		}
	}
	res := []Service{}
	for _, s := range found {
		res = append(res, s)
	}
	return res
}

// discover combines adb's own search with ours.
func discover() []Service {
	ch := make(chan []Service, 1)
	go func() { ch <- askWiFi(1200 * time.Millisecond) }()
	theirs := []Service{}
	if out, err := adb(5*time.Second, "mdns", "services"); err == nil {
		theirs = parseMDNS(out)
	}
	return mergeServices(<-ch, theirs)
}

func mergeServices(lists ...[]Service) []Service {
	res, seen := []Service{}, map[string]bool{}
	for _, l := range lists {
		for _, s := range l {
			if k := s.Kind + s.Name; !seen[k] {
				seen[k] = true
				res = append(res, s)
			}
		}
	}
	return res
}

func hostOf(addr string) string { h, _, _ := net.SplitHostPort(addr); return h }

// scanPorts looks for open ports on the phone that was just paired, for networks that block discovery.
// Android picks its port from this range.
func scanPorts(host string, try func(addr string) bool) bool {
	const workers = 300
	ports, open := make(chan int), make(chan int, 64)
	quit := make(chan struct{})
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range ports {
				c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(p)), 800*time.Millisecond)
				if err == nil {
					c.Close()
					select {
					case open <- p:
					case <-quit:
					}
				}
			}
		}()
	}
	go func() {
		defer func() { close(ports); wg.Wait(); close(open) }()
		stop := time.After(75 * time.Second)
		for p := 30000; p <= 61000; p++ {
			select {
			case ports <- p:
			case <-quit:
				return
			case <-stop:
				return
			}
		}
	}()
	defer close(quit)
	for p := range open {
		if try(net.JoinHostPort(host, strconv.Itoa(p))) {
			return true
		}
	}
	return false
}
