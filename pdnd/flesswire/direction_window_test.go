package flesswire

import (
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

func TestDirectionWindowReplayAndPartialACK(t *testing.T) {
	budget := newDirectionBudget()
	w := newDirectionWindow(budget)
	defer w.close()
	for _, body := range []string{"ABC", "DEF"} {
		if _, err := w.append(t.Context(), []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.acknowledge(1); err == nil {
		t.Fatal("未暴露数据被提前确认")
	}
	frame, err := w.next(t.Context(), 0)
	if err != nil || string(frame.payload) != "ABC" {
		t.Fatalf("首帧=%v %v", frame, err)
	}
	if err := w.acknowledge(2); err != nil {
		t.Fatal(err)
	}
	if budget.used != 6 || w.bytes != 6 {
		t.Fatal("部分ACK提前释放了仍持有的记录预算")
	}
	frame, err = w.next(t.Context(), 2)
	if err != nil || string(frame.payload) != "C" {
		t.Fatalf("部分回放=%v %v", frame, err)
	}
	if err := w.acknowledge(3); err != nil {
		t.Fatal(err)
	}
	if budget.used != 3 || w.bytes != 3 {
		t.Fatal("完整ACK未释放原记录")
	}
	frame, err = w.next(t.Context(), 3)
	if err != nil || string(frame.payload) != "DEF" {
		t.Fatal("下一记录不可回放")
	}
	if err := w.acknowledge(7); err == nil {
		t.Fatal("超出发送范围的ACK被接受")
	}
	if err := w.acknowledge(6); err != nil {
		t.Fatal(err)
	}
	if err := w.acknowledge(3); err != nil {
		t.Fatal("重复旧ACK应忽略")
	}
	if _, err := w.next(t.Context(), 5); err == nil {
		t.Fatal("已确认字节仍可回放")
	}
	if _, err := w.next(t.Context(), 7); err == nil {
		t.Fatal("回放跳过未发送字节")
	}
	if err := w.finish(); err != nil {
		t.Fatal(err)
	}
	frame, err = w.next(t.Context(), 6)
	if err != nil || frame.kind != directionFIN || frame.offset != 6 {
		t.Fatal("方向FIN位置错误")
	}
	if _, err := w.append(t.Context(), []byte("late")); !errors.Is(err, net.ErrClosed) {
		t.Fatal("FIN后仍可写入")
	}
	if budget.used != 0 {
		t.Fatal("确认结束后预算仍占用")
	}
}

func TestDirectionWindowResumeRejectsPreviouslyACKedOffset(t *testing.T) {
	w := newDirectionWindow(newDirectionBudget())
	defer w.close()
	if _, err := w.append(t.Context(), []byte("ABC")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.next(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if err := w.acknowledge(3); err != nil {
		t.Fatal(err)
	}
	if err := w.resume(2); err == nil {
		t.Fatal("恢复点倒退到已释放数据")
	}
	if err := w.resume(4); err == nil {
		t.Fatal("恢复点跳过未发送数据")
	}
	if err := w.resume(3); err != nil {
		t.Fatal(err)
	}
}

func TestDirectionWindowFINACKRequiresExposedMatchingFIN(t *testing.T) {
	w := newDirectionWindow(newDirectionBudget())
	defer w.close()
	if err := w.acknowledgeFIN(0); err == nil {
		t.Fatal("未发送FIN可被确认")
	}
	if _, err := w.append(t.Context(), []byte("ABC")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.next(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if err := w.finish(); err != nil {
		t.Fatal(err)
	}
	if err := w.acknowledgeFIN(3); err == nil {
		t.Fatal("未暴露FIN可被确认")
	}
	if _, err := w.next(t.Context(), 3); err != nil {
		t.Fatal(err)
	}
	if err := w.acknowledgeFIN(2); err == nil {
		t.Fatal("错误终点FIN可被确认")
	}
	if err := w.acknowledgeFIN(3); err != nil {
		t.Fatal(err)
	}
	if err := w.acknowledgeFIN(3); err != nil {
		t.Fatal("重复确认应幂等")
	}
	if w.bytes != 0 {
		t.Fatal("FIN确认未释放数据")
	}
}

func TestDirectionWindowBackpressureAndCancel(t *testing.T) {
	w := newDirectionWindow(newDirectionBudget())
	defer w.close()
	payload := bytes.Repeat([]byte{7}, directionPayloadMax)
	for range directionWindowBytes / directionPayloadMax {
		if _, err := w.append(t.Context(), payload); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if _, err := w.append(ctx, payload); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("满窗口取消=%v", err)
	}
	frame, err := w.next(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.acknowledge(uint64(len(frame.payload))); err != nil {
		t.Fatal(err)
	}
	if offset, err := w.append(t.Context(), payload); err != nil || offset != directionWindowBytes {
		t.Fatalf("腾出空间后写入=%d %v", offset, err)
	}
	closed := make(chan error, 1)
	go func() { _, err := w.append(t.Context(), payload); closed <- err }()
	w.close()
	select {
	case err := <-closed:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("关闭后背压=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("关闭未打断背压")
	}
	if w.budget.used != 0 {
		t.Fatal("关闭未释放owner预算")
	}
}

func TestDirectionWindowGlobalBudgetWakesOtherSession(t *testing.T) {
	budget := newDirectionBudget()
	var windows []*directionWindow
	defer func() {
		for _, w := range windows {
			w.close()
		}
	}()
	payload := bytes.Repeat([]byte{1}, directionPayloadMax)
	for range directionOwnerBytes / directionWindowBytes {
		w := newDirectionWindow(budget)
		windows = append(windows, w)
		for range directionWindowBytes / directionPayloadMax {
			if _, err := w.append(t.Context(), payload); err != nil {
				t.Fatal(err)
			}
		}
	}
	waiting := newDirectionWindow(budget)
	defer waiting.close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := waiting.append(ctx, payload); done <- err }()
	windows[0].close()
	if err := <-done; err != nil {
		t.Fatal("别的会话归还额度没有唤醒等待者：", err)
	}
	if budget.used > directionOwnerBytes {
		t.Fatal("owner总预算越界")
	}
}

func TestDirectionWindowRecordLimitAndWaitingReaderClose(t *testing.T) {
	w := newDirectionWindow(newDirectionBudget())
	defer w.close()
	for range directionWindowRecords {
		if _, err := w.append(t.Context(), []byte{1}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if _, err := w.append(ctx, []byte{2}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("记录数没有上限")
	}
	done := make(chan error, 1)
	go func() { _, err := w.next(t.Context(), directionWindowRecords); done <- err }()
	w.close()
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("关闭未唤醒待读方")
	}
}
