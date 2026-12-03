package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 重算结果分批替换：每个对象的命中与判定跟着它自己那一批走（同一个事务里删旧写新），一条不多、一条不少；
// 某一批失败就停，后面的批不动（留着旧的，下一轮再算）。
func TestReplaceInChunksKeepsEachObjectTogether(t *testing.T) {
	type hit struct {
		id uuid.UUID
		n  int
	}
	type verdict struct{ id uuid.UUID }
	s := New(nil, nil, nil) // 没接事务管理器时 inTx 直接执行
	ids := make([]uuid.UUID, behaviorReplaceBatch*2+5)
	var hits []hit
	var verdicts []verdict
	for i := range ids {
		ids[i] = uuid.New()
		if i%3 == 0 { // 三分之一的对象有命中，各两条
			hits = append(hits, hit{ids[i], 1}, hit{ids[i], 2})
		}
		if i%6 == 0 {
			verdicts = append(verdicts, verdict{ids[i]})
		}
	}
	var chunks, gotHits, gotVerdicts int
	seen := map[uuid.UUID]bool{}
	err := replaceInChunks(context.Background(), s, ids, hits, func(h hit) uuid.UUID { return h.id },
		verdicts, func(v verdict) uuid.UUID { return v.id },
		func(_ context.Context, chunk []uuid.UUID, hs []hit, vs []verdict) error {
			chunks++
			if len(chunk) > behaviorReplaceBatch {
				t.Errorf("一批 %d 个，超过上限 %d", len(chunk), behaviorReplaceBatch)
			}
			in := map[uuid.UUID]bool{}
			for _, id := range chunk {
				if seen[id] {
					t.Errorf("对象 %s 出现在两批里", id)
				}
				seen[id], in[id] = true, true
			}
			for _, h := range hs {
				if !in[h.id] {
					t.Errorf("命中跟错了批：%s", h.id)
				}
			}
			for _, v := range vs {
				if !in[v.id] {
					t.Errorf("判定跟错了批：%s", v.id)
				}
			}
			gotHits += len(hs)
			gotVerdicts += len(vs)
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if chunks != 3 || len(seen) != len(ids) || gotHits != len(hits) || gotVerdicts != len(verdicts) {
		t.Fatalf("批数 %d（要 3），对象 %d/%d，命中 %d/%d，判定 %d/%d", chunks, len(seen), len(ids), gotHits, len(hits), gotVerdicts, len(verdicts))
	}

	boom := errors.New("boom")
	calls := 0
	err = replaceInChunks(context.Background(), s, ids, hits, func(h hit) uuid.UUID { return h.id },
		verdicts, func(v verdict) uuid.UUID { return v.id },
		func(context.Context, []uuid.UUID, []hit, []verdict) error {
			calls++
			if calls == 2 {
				return boom
			}
			return nil
		})
	if !errors.Is(err, boom) || calls != 2 {
		t.Fatalf("第二批失败应停下并报出：calls=%d err=%v", calls, err)
	}
}

// 重作业另起协程跑、带时限；上一趟没跑完时这一趟跳过，不叠着跑。
func TestStartJobRunsOffLoopWithDeadlineAndSkipsWhileBusy(t *testing.T) {
	s := New(nil, nil, nil)
	var busy sync.Mutex
	started, release := make(chan time.Time, 2), make(chan struct{})
	job := func(ctx context.Context) error {
		dl, _ := ctx.Deadline()
		started <- dl
		<-release
		return nil
	}
	before := time.Now()
	s.startJob(context.Background(), &busy, "t", time.Minute, job) // 立刻返回：作业卡在 release 上也不挡调用方
	dl := <-started
	if dl.IsZero() || dl.Before(before.Add(50*time.Second)) || dl.After(time.Now().Add(time.Minute)) {
		t.Fatalf("作业应带一分钟的时限，得 %v", dl)
	}
	s.startJob(context.Background(), &busy, "t", time.Minute, job)
	select {
	case <-started:
		t.Fatal("上一趟没完，这一趟不该开跑")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	// 跑完以后能再起
	deadline := time.Now().Add(2 * time.Second)
	for !busy.TryLock() {
		if time.Now().After(deadline) {
			t.Fatal("作业结束后应放开标记")
		}
		time.Sleep(5 * time.Millisecond)
	}
	busy.Unlock()
}
