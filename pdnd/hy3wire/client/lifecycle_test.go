package hy3client

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

func TestClosedSessionAndDatagramBounds(t *testing.T) {
	c := &Client{udpEnabled: true, closed: make(chan struct{}), udpByID: make(map[uint32]*UDPSession)}
	s, err := c.ListenUDP()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTo(make([]byte, 4097), "example.test:53"); err == nil {
		t.Fatal("接受超大 UDP")
	}
	_ = s.Close()
	if err := s.WriteTo([]byte("x"), "example.test:53"); !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
	_ = c.Close()
	if _, err := c.ListenUDP(); !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
}

func TestDefragBudgetAndExpiry(t *testing.T) {
	s := &UDPSession{}
	if _, ok := s.defrag(1, 0, 2, make([]byte, 3000)); ok {
		t.Fatal("提前交付")
	}
	if _, ok := s.defrag(1, 1, 2, make([]byte, 3000)); ok {
		t.Fatal("重组超出预算")
	}
	if _, ok := s.defrag(2, 0, 2, []byte("a")); ok {
		t.Fatal("提前交付")
	}
	for i := range s.frags {
		if s.frags[i].used {
			s.frags[i].expires = time.Now().Add(-time.Second)
		}
	}
	if _, ok := s.defrag(2, 1, 2, []byte("b")); ok {
		t.Fatal("已过期分片被拼接")
	}
}

func TestDialRequiresTLS(t *testing.T) {
	if _, err := Dial(context.Background(), Options{Password: "fixture"}); err == nil {
		t.Fatal("缺 TLS 不应 panic 或拨号")
	}
}
