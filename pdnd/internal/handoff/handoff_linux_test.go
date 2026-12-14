package handoff

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestTransfer(t *testing.T) {
	manifest := os.Getenv("TEST_HANDOFF")
	child := manifest != ""
	if child {
		check(t, Import(manifest))
		if Ready() == nil || Activate() == nil {
			t.Fatal("未认领就放行")
		}
	}
	ln, err := Listen("tcp4", "127.0.0.1:0")
	check(t, err)
	defer ln.Close()
	pc, err := ListenPacket("udp4", "127.0.0.1:0")
	check(t, err)
	defer pc.Close()
	tag := byte('P')
	if child {
		tag = 'C'
	}
	go func() {
		for {
			c, e := ln.Accept()
			if e != nil {
				return
			}
			go func() {
				defer c.Close()
				var b [1]byte
				for {
					if _, e := c.Read(b[:]); e != nil {
						return
					}
					if _, e := c.Write([]byte{tag}); e != nil {
						return
					}
				}
			}()
		}
	}()
	go func() {
		b := make([]byte, 65536)
		for {
			var n int
			var a net.Addr
			var e error
			if os.Getenv("TEST_BATCH") == "1" {
				n, _, _, a, e = pc.(*packet).ReadMsgUDP(b, nil)
			} else {
				n, a, e = pc.ReadFrom(b)
			}
			if e != nil {
				return
			}
			b[0] = tag
			if _, e = pc.WriteTo(b[:n], a); e != nil {
				return
			}
		}
	}()
	if child {
		check(t, Ready())
		ctl := os.NewFile(3, "ready")
		defer ctl.Close()
		_, err = ctl.Write([]byte{1})
		check(t, err)
		var b [1]byte
		_, err = io.ReadFull(os.Stdin, b[:])
		check(t, err)
		check(t, Activate())
		_, err = io.ReadFull(os.Stdin, b[:])
		check(t, err)
		next, err := Export()
		check(t, err)
		next.Abort()
		return
	}
	dial := func(a net.Addr) net.Conn {
		c, err := net.DialTimeout(a.Network(), a.String(), time.Second)
		check(t, err)
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	probe := func(c net.Conn, want byte) {
		t.Helper()
		check(t, c.SetDeadline(time.Now().Add(3*time.Second)))
		_, err := c.Write([]byte{1})
		check(t, err)
		var b [1]byte
		_, err = io.ReadFull(c, b[:])
		check(t, err)
		if b[0] != want {
			t.Fatalf("%v: got %c want %c", c.LocalAddr(), b[0], want)
		}
	}
	oldTCP, oldUDP := dial(ln.Addr()), dial(pc.LocalAddr())
	aborted, err := Export()
	check(t, err)
	aborted.Abort()
	aborted.Abort()
	probe(oldTCP, 'P')
	probe(oldUDP, 'P')
	tr, err := Export()
	check(t, err)
	defer tr.Abort()
	r, w, err := os.Pipe()
	check(t, err)
	defer r.Close()
	defer w.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTransfer$")
	cmd.Env = append(os.Environ(), "TEST_HANDOFF="+tr.Manifest)
	cmd.ExtraFiles = append([]*os.File{w}, tr.Files...)
	cmd.Stderr = os.Stderr
	cmd.Stdout = os.Stderr
	ctl, err := cmd.StdinPipe()
	check(t, err)
	defer ctl.Close()
	check(t, cmd.Start())
	check(t, w.Close())
	var b [1]byte
	_, err = io.ReadFull(r, b[:])
	check(t, err)
	probe(dial(ln.Addr()), 'P')
	probe(oldUDP, 'P')
	if !errors.Is(tr.Commit(func() error { return io.ErrClosedPipe }), io.ErrClosedPipe) {
		t.Fatal("主进程切换失败却放弃监听")
	}
	probe(dial(ln.Addr()), 'P')
	probe(oldUDP, 'P')
	check(t, tr.Commit(func() error { return nil }))
	defer func() { check(t, tr.Finish()) }()
	if _, err = ln.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("父代仍接客: %v", err)
	}
	_, err = ctl.Write(b[:])
	check(t, err)
	probe(oldTCP, 'P')
	probe(dial(ln.Addr()), 'C')
	probe(oldUDP, 'P')
	fresh := dial(pc.LocalAddr())
	probe(fresh, 'C')
	probe(oldUDP, 'P')
	check(t, tr.Finish())
	probe(fresh, 'C')
	probe(oldUDP, 'C')
	probe(oldTCP, 'P')
	_, err = ctl.Write(b[:])
	check(t, err)
	check(t, cmd.Wait())
}

func TestBatchTransfer(t *testing.T) { t.Setenv("TEST_BATCH", "1"); TestTransfer(t) }

func TestChangedSnapshot(t *testing.T) {
	l, err := Listen("tcp", "127.0.0.1:0")
	check(t, err)
	tr, err := Export()
	check(t, err)
	defer tr.Abort()
	check(t, l.Close())
	if tr.Commit(func() error { t.Fatal("监听已失效仍切换主进程"); return nil }) == nil {
		t.Fatal("快照过期仍能切流")
	}
	tr.Abort()
	empty, err := Export()
	check(t, err)
	defer empty.Abort()
	if len(empty.Files) != 0 {
		t.Fatal("关闭后未注销")
	}
}
