package main

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

func iconStream(end bool) []byte {
	var b bytes.Buffer
	b.WriteString("PTICONS1")
	for _, x := range []string{"com.a", "bad name;", "com.b"} {
		for _, s := range []string{x, "Name of " + x} {
			binary.Write(&b, binary.BigEndian, int32(len(s)))
			b.WriteString(s)
		}
		b.WriteByte(1)
		binary.Write(&b, binary.BigEndian, int32(3))
		b.WriteString("png")
	}
	if end {
		binary.Write(&b, binary.BigEndian, int32(-1))
	}
	return b.Bytes()
}

func TestIconStream(t *testing.T) {
	got := []Face{}
	add := func(f Face) { got = append(got, f) }
	if err := parseFaces(bytes.NewReader(iconStream(true)), add); err != nil || len(got) != 2 || got[1].Label != "Name of com.b" || string(got[1].PNG) != "png" {
		t.Fatal(got, err)
	}
	for _, x := range [][]byte{iconStream(false), iconStream(true)[:40], []byte("sh: app_process: not found"), nil, append([]byte("PTICONS1"), 0x7f, 0xff, 0xff, 0xff)} {
		if err := parseFaces(bytes.NewReader(x), func(Face) {}); err == nil || strings.Contains(err.Error(), "end") && err == errEnd {
			t.Errorf("%q accepted", x)
		}
	}
}
