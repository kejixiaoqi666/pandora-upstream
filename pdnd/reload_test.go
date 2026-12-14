//go:build linux

package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// 测试进程扮演上一代与新代：上一代起新代并打印它的 PID，两者都一直睡着。
func TestReloadHelperProcess(t *testing.T) {
	switch os.Getenv("PDND_RELOAD_HELPER") {
	case "predecessor":
		cmd := exec.Command(os.Args[0], "-test.run=^TestReloadHelperProcess$")
		cmd.Env = append(os.Environ(), "PDND_RELOAD_HELPER=main")
		if err := cmd.Start(); err != nil {
			os.Exit(2)
		}
		fmt.Println(cmd.Process.Pid)
		select {}
	case "main":
		select {}
	}
}

// fakeMain 模拟运行中的旧版进程：按 answer 作答；答的不是 ok（拒绝交接）时，
// 和旧版一样关掉 reload.sock，重建面板会话后才重新监听。
func fakeMain(t *testing.T, answer func() string) (string, *atomic.Int32) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "reload.sock")
	var asked atomic.Int32
	var mu sync.Mutex
	stopped := false
	listen := func() net.Listener {
		mu.Lock()
		defer mu.Unlock()
		if stopped {
			return nil
		}
		l, err := net.Listen("unix", path)
		if err != nil {
			return nil
		}
		return l
	}
	l := listen()
	if l == nil {
		t.Fatal("监听失败")
	}
	cur := l
	done := make(chan struct{})
	go func() {
		defer close(done)
		for l != nil {
			c, err := l.Accept()
			if err != nil {
				return
			}
			asked.Add(1)
			a := answer()
			fmt.Fprintln(c, a)
			c.Close()
			if a != "ok" {
				l.Close() // 连带删掉套接字文件
				time.Sleep(300 * time.Millisecond)
				l = listen()
				mu.Lock()
				cur = l
				mu.Unlock()
			}
		}
	}()
	t.Cleanup(func() {
		mu.Lock()
		stopped = true
		if cur != nil {
			cur.Close()
		}
		mu.Unlock()
		<-done
	})
	return path, &asked
}

func TestRequestReloadRetiresLingeringPredecessor(t *testing.T) {
	pred := exec.Command(os.Args[0], "-test.run=^TestReloadHelperProcess$")
	pred.Env = append(os.Environ(), "PDND_RELOAD_HELPER=predecessor")
	out, err := pred.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := pred.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	mainPID, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(mainPID, syscall.SIGKILL) })
	var predAlive atomic.Bool
	predAlive.Store(true)
	exited := make(chan struct{})
	go func() {
		_ = pred.Wait()
		predAlive.Store(false)
		close(exited)
	}()
	t.Cleanup(func() { _ = pred.Process.Kill(); <-exited })

	// 上一代退出后，新代的 UDP 转发队列还没读完时先报一次尚未排空，之后才接受交接。
	var after atomic.Int32
	path, _ := fakeMain(t, func() string {
		if predAlive.Load() {
			return errPredecessor.Error()
		}
		if after.Add(1) == 1 {
			return "handoff: 上一代尚未排空"
		}
		return "ok"
	})
	if err := requestReload(path, mainPID); err != nil {
		t.Fatalf("上一代残留时热升级应能推进：%v", err)
	}
	select {
	case <-exited:
	default:
		t.Fatal("上一代没被结束")
	}
	if err := syscall.Kill(mainPID, 0); err != nil {
		t.Fatalf("新代不该被动：%v", err)
	}
}

// 主进程的父进程不是同名同服务的上一代（如手工运行）时，不发信号，原样报错。
func TestRequestReloadLeavesUnrelatedParentAlone(t *testing.T) {
	path, asked := fakeMain(t, func() string { return errPredecessor.Error() })
	err := requestReload(path, os.Getpid())
	if err == nil || !strings.Contains(err.Error(), errPredecessor.Error()) {
		t.Fatalf("err = %v", err)
	}
	if asked.Load() != 1 {
		t.Fatalf("不该重试，问了 %d 次", asked.Load())
	}
	if err := syscall.Kill(os.Getppid(), 0); err != nil {
		t.Fatalf("父进程不该被结束：%v", err)
	}
}
