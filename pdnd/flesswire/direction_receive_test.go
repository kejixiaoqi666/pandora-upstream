package flesswire

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestDirectionReceiverDeduplicatesMigratedPrefix(t *testing.T) {
	var receiver directionReceiver
	var got bytes.Buffer
	consume := func(b []byte) error { _, err := got.Write(b); return err }
	for _, frame := range []directionFrame{
		{kind: directionData, offset: 0, payload: []byte("ABC")},
		{kind: directionData, offset: 0, payload: []byte("ABCDE")},
		{kind: directionData, offset: 3, payload: []byte("DE")},
		{kind: directionData, offset: 5, payload: []byte("FGH")},
	} {
		if _, err := receiver.accept(frame, consume); err != nil {
			t.Fatal(err)
		}
	}
	if got.String() != "ABCDEFGH" || receiver.position() != 8 {
		t.Fatalf("迁移后字节=%q", got.String())
	}
	fin := directionFrame{kind: directionFIN, offset: 8}
	for range 2 {
		if _, err := receiver.accept(fin, consume); !errors.Is(err, io.EOF) {
			t.Fatal("重复FIN位置未保留")
		}
	}
	if _, err := receiver.accept(directionFrame{kind: directionData, offset: 0, payload: []byte("ABC")}, consume); err != nil {
		t.Fatal("FIN后已消费的重复前缀应忽略")
	}
	if _, err := receiver.accept(directionFrame{kind: directionData, offset: 8, payload: []byte("late")}, consume); err == nil {
		t.Fatal("FIN后新数据被接受")
	}
}

func TestDirectionReceiverRejectsGapsAndUnconsumedACK(t *testing.T) {
	var receiver directionReceiver
	failure := errors.New("fixture consumer closed")
	if next, err := receiver.accept(directionFrame{kind: directionData, payload: []byte("ABC")}, func([]byte) error { return failure }); !errors.Is(err, failure) || next != 0 {
		t.Fatal("未消费数据被确认")
	}
	for _, frame := range []directionFrame{
		{kind: directionData, offset: 1, payload: []byte("gap")},
		{kind: directionFIN, offset: 1},
		{kind: directionACK},
	} {
		if _, err := receiver.accept(frame, func([]byte) error { t.Error("非法帧触发消费"); return nil }); err == nil {
			t.Fatal("非法序号或方向被接受")
		}
	}
	if receiver.position() != 0 {
		t.Fatal("拒绝帧改变了接收位置")
	}
}
