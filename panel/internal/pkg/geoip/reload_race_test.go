package geoip

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// writeBlankXdb 原子地写一个全零的 xdb 形状文件（256 字节头 + 524288 字节向量索引 + size 额外字节）：
// 能被打开，查询没有结果，只用来让热换和查询并发跑起来。每次 size 不同，热换才看得出文件变了。
func writeBlankXdb(t *testing.T, path string, extra int) {
	t.Helper()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, make([]byte, 256+524288+extra), 0o600); err != nil {
		t.Error(err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Error(err)
	}
}

// 热换在锁内替换并关闭旧搜索器，同时有查询、状态页取版本在跑：go test -race 下不得有数据竞争，
// 也不得查询到已关闭的搜索器而 panic。
func TestLookupConcurrentWithReload(t *testing.T) {
	dir := t.TempDir()
	v4, v6 := filepath.Join(dir, "v4.xdb"), filepath.Join(dir, "v6.xdb")
	writeBlankXdb(t, v4, 0)
	writeBlankXdb(t, v6, 0)
	r, err := Open(v4, v6, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for _, ip := range []string{"8.8.8.8", "1.1.1.1", "2001:4860:4860::8888", "2606:4700:4700::1111"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					r.Lookup(ip)
					r.Versions()
				}
			}
		}()
	}

	for i := 1; i <= 40; i++ {
		writeBlankXdb(t, v4, i)
		writeBlankXdb(t, v6, i)
		r.nextReload.Store(0) // 让下一次查询马上去检查文件
		time.Sleep(2 * time.Millisecond)
	}
	close(stop)
	wg.Wait()

	// 最后一轮可能还没被查询抢到检查名额；并发已停，再手动检查一次，确认最终换上了最新文件
	r.nextReload.Store(0)
	r.maybeReload()
	if got, want := r.v4File.size, int64(256+524288+40); got != want {
		t.Fatalf("热换后 v4 库大小=%d，期望 %d", got, want)
	}
}
