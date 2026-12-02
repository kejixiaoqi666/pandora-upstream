package framing

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

func TestMessageRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	in := &nodev1.SessionRequest{Seq: 7, Body: &nodev1.SessionRequest_Hello{Hello: &nodev1.Hello{AgentVersion: "v1", Transport: nodev1.Transport_TRANSPORT_WEBSOCKET}}}
	if err := WriteMessage(&buf, in); err != nil {
		t.Fatal(err)
	}
	if buf.Len() < 5 || buf.Bytes()[0] != KindMessage {
		t.Fatalf("帧头不对：%x", buf.Bytes()[:5])
	}
	var out nodev1.SessionRequest
	if err := Read(&buf, &out); err != nil {
		t.Fatal(err)
	}
	if out.GetSeq() != 7 || out.GetHello().GetAgentVersion() != "v1" || out.GetHello().GetTransport() != nodev1.Transport_TRANSPORT_WEBSOCKET {
		t.Fatalf("解出来不一致：%v", &out)
	}
	if err := Read(&buf, &out); !errors.Is(err, io.EOF) {
		t.Fatalf("读完应是 EOF：%v", err)
	}
}

func TestStatusFrame(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteStatus(&buf, CodeReenroll, "接入身份已失效"); err != nil {
		t.Fatal(err)
	}
	var m nodev1.SessionResponse
	err := Read(&buf, &m)
	var st *Status
	if !errors.As(err, &st) || st.Code != CodeReenroll || st.Reason != "接入身份已失效" {
		t.Fatalf("应解出状态帧：%v", err)
	}
}

// 原因太长时截断，且不能把一个多字节字符截成半个。
func TestStatusReasonTruncatesOnRuneBoundary(t *testing.T) {
	var buf bytes.Buffer
	long := strings.Repeat("面", 600) // 1800 字节
	if err := WriteStatus(&buf, CodeUnavailable, long); err != nil {
		t.Fatal(err)
	}
	var m nodev1.SessionResponse
	var st *Status
	if err := Read(&buf, &m); !errors.As(err, &st) {
		t.Fatalf("%v", err)
	}
	if len(st.Reason) > 1024 || len(st.Reason)%3 != 0 || !strings.HasPrefix(long, st.Reason) {
		t.Fatalf("截断不对：len=%d", len(st.Reason))
	}
}

func TestRejectsOversizedAndTruncated(t *testing.T) {
	// 声明超过上限的长度：不分配、直接拒
	hdr := []byte{KindMessage, 0xff, 0xff, 0xff, 0xff}
	var m nodev1.SessionRequest
	if err := Read(bytes.NewReader(hdr), &m); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("应拒超大帧：%v", err)
	}
	// 载荷只到一半
	half := []byte{KindMessage, 0, 0, 0, 10, 1, 2, 3}
	if err := Read(bytes.NewReader(half), &m); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("半截帧应是 UnexpectedEOF：%v", err)
	}
	// 不认识的类型
	bad := []byte{9, 0, 0, 0, 0}
	if err := Read(bytes.NewReader(bad), &m); !errors.Is(err, ErrBadFrame) {
		t.Fatalf("未知类型应拒：%v", err)
	}
	// 状态帧少于 2 字节
	short := []byte{KindStatus, 0, 0, 0, 1, 0}
	if err := Read(bytes.NewReader(short), &m); !errors.Is(err, ErrBadFrame) {
		t.Fatalf("短状态帧应拒：%v", err)
	}
}
