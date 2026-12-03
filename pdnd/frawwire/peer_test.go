package frawwire

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pion/transport/v5/stdnet"
)

func TestPeerAuthenticatedSignalAndStreams(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	network, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	var serverPeer *Peer
	handler := NewSignalHandler(func(user string) (string, bool) { return "public-password-fixture", user == "public-user-fixture" }, func(_ context.Context, user, offer string) (string, error) {
		peer, err := NewPeer(ctx, PeerOptions{Network: network, AllowRemoteIP: func(ip net.IP) bool { return ip.IsLoopback() }, AllowIP: func(ip net.IP) bool { return ip.IsLoopback() }, Handle: func(_ context.Context, c net.Conn) { _, _ = io.Copy(c, c) }})
		if err != nil {
			return "", err
		}
		serverPeer = peer
		return peer.Answer(ctx, offer)
	})
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	client, err := NewPeer(ctx, PeerOptions{Network: network, AllowRemoteIP: func(ip net.IP) bool { return ip.IsLoopback() }, AllowIP: func(ip net.IP) bool { return ip.IsLoopback() }})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	offer, err := client.Offer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := ExchangeSignal(ctx, server.Client(), server.URL, "public-user-fixture", "public-password-fixture", offer)
	if err != nil {
		t.Fatal(err)
	}
	defer serverPeer.Close()
	if err := client.ApplyAnswer(answer); err != nil {
		t.Fatal(err)
	}
	if err := client.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		stream, err := client.Open(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_ = stream.SetDeadline(time.Now().Add(3 * time.Second))
		payload := bytes.Repeat([]byte("public-stream-fixture"), 2000)
		writeDone := make(chan error, 1)
		go func() { _, err := stream.Write(payload); writeDone <- err }()
		got := make([]byte, len(payload))
		// 小块读取检验 DataChannel 消息剩余字节没有丢失。
		for offset := 0; offset < len(got); {
			n, err := stream.Read(got[offset:min(offset+97, len(got))])
			if err != nil {
				t.Fatal(err)
			}
			offset += n
		}
		if !bytes.Equal(got, payload) {
			t.Fatal("消息转流丢失数据")
		}
		if err := <-writeDone; err != nil {
			t.Fatal(err)
		}
		readDone := make(chan error, 1)
		go func() { _, err := stream.Read(make([]byte, 1)); readDone <- err }()
		_ = stream.Close()
		select {
		case err := <-readDone:
			if err == nil {
				t.Fatal("关闭后读取仍成功")
			}
		case <-time.After(time.Second):
			t.Fatal("关闭通道未立即打断本地读取")
		}
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Open(ctx); err == nil {
		t.Fatal("关闭后仍能开流")
	}
}

func TestSignalClientRejectsHTTPAndRedirect(t *testing.T) {
	if _, err := ExchangeSignal(t.Context(), nil, "http://signal.example.test", "u", "p", "offer"); err == nil {
		t.Fatal("明文信令被接受")
	}
	var forwarded bool
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forwarded = true; w.WriteHeader(http.StatusOK) }))
	defer target.Close()
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	if _, err := ExchangeSignal(t.Context(), source.Client(), source.URL, "u", "p", "offer"); err == nil {
		t.Fatal("重定向信令被接受")
	}
	if forwarded {
		t.Fatal("凭据被转给其它端点")
	}
}
