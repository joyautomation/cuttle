package links

import (
	"io"
	"net"
	"testing"
	"time"
)

func TestProbe(t *testing.T) {
	serve := func(f func(net.Conn)) string {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go f(c)
			}
		}()
		return "tcp://" + ln.Addr().String()
	}
	answer := func(b ...byte) func(net.Conn) {
		return func(c net.Conn) {
			defer c.Close()
			head := make([]byte, 2)
			if _, err := io.ReadFull(c, head); err != nil || head[0] != 0x10 {
				t.Errorf("not a CONNECT: %x, %v", head, err)
			}
			if _, err := io.ReadFull(c, make([]byte, head[1])); err != nil {
				t.Errorf("the packet is shorter than it says: %v", err)
			}
			c.Write(b)
			io.Copy(io.Discard, c)
		}
	}
	silent := serve(func(c net.Conn) { io.Copy(io.Discard, c) })
	for name, c := range map[string]struct{ at, want string }{
		"a broker":         {serve(answer(0x20, 2, 0, 0)), Answers},
		"one that refuses": {serve(answer(0x20, 2, 0, 5)), Down},
		"no broker":        {serve(func(c net.Conn) { io.CopyN(io.Discard, c, 1); c.Write([]byte("HTTP/1.1 400")); c.Close() }), Down},
		"one that hangs":   {silent, Silent},
		"nobody":           {CutOff, Down},
	} {
		if got := Probe(t.Context(), c.at); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
	w := &Watch{Broker: silent}
	if began := time.Now(); w.State() != "" || time.Since(began) > time.Second {
		t.Error("the first look is waited for")
	}
}

// What was found long ago isn't said of now: the page would name the wrong reason.
func TestAnOldLookIsNone(t *testing.T) {
	w := &Watch{Broker: CutOff, last: Answers, at: time.Now().Add(-10 * time.Second)}
	if got := w.State(); got != Answers {
		t.Errorf("10 s old: %q", got)
	}
	w = &Watch{Broker: CutOff, last: Answers, at: time.Now().Add(-time.Minute)}
	if got := w.State(); got != "" {
		t.Errorf("a minute old: %q", got)
	}
}
