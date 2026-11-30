package flesswire

import (
	"bytes"
	"encoding/hex"
	"io"
	"math"
	"testing"
)

func TestDirectionFrameGolden(t *testing.T) {
	for _, tc := range []struct {
		frame directionFrame
		hex   string
	}{
		{directionFrame{kind: directionData, offset: 5, payload: []byte("ABC")}, "0100000000000000050003414243"},
		{directionFrame{kind: directionACK, offset: 8}, "0200000000000000080000"},
		{directionFrame{kind: directionFIN, offset: 8}, "0300000000000000080000"},
		{directionFrame{kind: directionFINACK, offset: 8}, "0400000000000000080000"},
	} {
		var wire bytes.Buffer
		if err := writeDirectionFrame(&wire, tc.frame); err != nil {
			t.Fatal(err)
		}
		want, err := hex.DecodeString(tc.hex)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(wire.Bytes(), want) {
			t.Fatalf("帧=%x want=%s", wire.Bytes(), tc.hex)
		}
		got, err := readDirectionFrame(&wire)
		if err != nil || got.kind != tc.frame.kind || got.offset != tc.frame.offset || !bytes.Equal(got.payload, tc.frame.payload) {
			t.Fatalf("解帧失败：%v", err)
		}
	}
}

func TestDirectionFrameRejectsMalformed(t *testing.T) {
	for _, value := range []string{
		"ff00000000000000000000", "0100000000000000000000", "020000000000000000000141",
		"0100000000000000004001", "01ffffffffffffffff000141", "010000000000000000000241",
	} {
		wire, err := hex.DecodeString(value)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := readDirectionFrame(bytes.NewReader(wire)); err == nil {
			t.Fatalf("非法帧被接受：%s", value)
		}
	}
	for _, frame := range []directionFrame{{kind: directionData, offset: math.MaxUint64, payload: []byte{1}}, {kind: directionACK, payload: []byte{1}}, {kind: 255}} {
		if err := writeDirectionFrame(io.Discard, frame); err == nil {
			t.Fatal("非法本地帧被编码")
		}
	}
}
