package main

import (
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// A phone that leaves the port out of its first answer, as some do.
func TestAskWiFi(t *testing.T) {
	phone, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer phone.Close()
	go func() {
		b := make([]byte, 2000)
		for {
			n, from, err := phone.ReadFromUDP(b)
			if err != nil {
				return
			}
			var q dnsmessage.Message
			if q.Unpack(b[:n]) != nil {
				continue
			}
			name := q.Questions[0].Name
			m := dnsmessage.Message{Header: dnsmessage.Header{Response: true, Authoritative: true}}
			h := dnsmessage.ResourceHeader{Name: name, Class: dnsmessage.ClassINET | 1<<15, TTL: 10}
			if q.Questions[0].Type == dnsmessage.TypePTR {
				m.Answers = []dnsmessage.Resource{{Header: h, Body: &dnsmessage.PTRResource{PTR: dnsmessage.MustNewName("adb-AB (2)." + name.String())}}}
			} else {
				m.Answers = []dnsmessage.Resource{{Header: h, Body: &dnsmessage.SRVResource{Port: 41234, Target: dnsmessage.MustNewName("Android.local.")}}}
			}
			out, _ := m.Pack()
			phone.WriteToUDP(out, from)
		}
	}()
	c, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer c.Close()
	got := ask(c, phone.LocalAddr().(*net.UDPAddr), 500*time.Millisecond)
	if len(got) != 2 || got[0].Name != "adb-AB (2)" || got[0].Addr != "127.0.0.1:41234" {
		t.Fatalf("%+v", got)
	}
}

func TestScanFindsThePort(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:45901")
	if err != nil {
		t.Skip(err)
	}
	defer l.Close()
	start := time.Now()
	if !scanPorts("127.0.0.1", func(a string) bool { return a == "127.0.0.1:45901" }) {
		t.Fatal("not found")
	}
	t.Log(time.Since(start))
}

func TestReachExplains(t *testing.T) {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	if err := reach(addr, ""); err != nil {
		t.Fatal(err)
	}
	l.Close()
	if err := reach(addr, "pairing"); err == nil || !strings.Contains(err.Error(), "pairing box") {
		t.Fatal(err)
	}
}
