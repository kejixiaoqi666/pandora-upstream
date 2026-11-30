package frawwire

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPresharedHTTPRealPeer(t *testing.T) {
	users := &presharedUsers{password: "public-http-fixture"}
	r, opts := registryFixture(t, users)
	h := NewPresharedHandler(users.lookup, func(ctx context.Context, user, session string) ([]byte, error) {
		wire, err := r.Prepare(ctx, user, session, "controlled", time.Minute, opts)
		if err != nil {
			t.Log("prepare rejected")
		}
		return wire, err
	}, func(ctx context.Context, user, session string, wire []byte) error {
		_, err := r.StartWithSetup(ctx, user, session, wire, func(_ context.Context, c net.Conn) { _, _ = io.Copy(c, c) }, nil)
		if err != nil {
			t.Log("start rejected")
		}
		return err
	})
	server := httptest.NewTLSServer(h)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	clientOpts := opts
	clientOpts.AllowIP = func(ip net.IP) bool { return ip.IsLoopback() }
	peer, err := ConnectPreshared(t.Context(), ctx, server.Client(), server.URL, "public-user-fixture", users.password, strings.Repeat("02", 16), clientOpts)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	c, err := peer.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(time.Second))
	go func() { _, _ = c.Write([]byte("fixture")) }()
	b := make([]byte, 7)
	if _, err := io.ReadFull(c, b); err != nil || string(b) != "fixture" {
		t.Fatalf("真实分发子流失败: %v", err)
	}
}

func TestPresharedHTTPAuthenticationAndReplay(t *testing.T) {
	var calls atomic.Int32
	h := NewPresharedHandler(func(user string) (string, bool) {
		return "public-http-fixture", user == "public-user"
	}, func(ctx context.Context, user, session string) ([]byte, error) {
		if !SignalCredentialMatches(ctx, "public-http-fixture") || user != "public-user" || session != strings.Repeat("01", 16) {
			t.Error("分发未绑定本次认证身份")
		}
		calls.Add(1)
		return []byte(`{"fixture":true}`), nil
	}, nil)
	server := httptest.NewTLSServer(h)
	defer server.Close()
	ctx := t.Context()
	var challenge SignalChallenge
	if err := postSignal(ctx, server.Client(), server.URL, "/preshared/challenge", map[string]int{"version": 1}, &challenge); err != nil {
		t.Fatal(err)
	}
	request := PresharedRequest{Version: 1, Action: "prepare", User: "public-user", Session: strings.Repeat("01", 16), Challenge: challenge.Challenge}
	proof, err := presharedRequestProof(request, "public-http-fixture")
	if err != nil {
		t.Fatal(err)
	}
	request.Proof = base64.RawURLEncoding.EncodeToString(proof)
	var response PresharedResponse
	if err := postSignal(ctx, server.Client(), server.URL, "/preshared/prepare", request, &response); err != nil || calls.Load() != 1 || string(response.Description) != `{"fixture":true}` {
		t.Fatalf("分发失败: %v", err)
	}
	if err := postSignal(ctx, server.Client(), server.URL, "/preshared/prepare", request, &response); err == nil || calls.Load() != 1 {
		t.Fatal("重放调用了分发回调")
	}
}

func TestPresharedHTTPRejectsTampering(t *testing.T) {
	for _, field := range []string{"user", "session", "action", "proof", "description", "plaintext", "null"} {
		t.Run(field, func(t *testing.T) {
			calls := 0
			h := NewPresharedHandler(func(string) (string, bool) { return "public-http-fixture", true }, func(context.Context, string, string) ([]byte, error) {
				calls++
				return []byte(`{}`), nil
			}, func(context.Context, string, string, []byte) error { calls++; return nil })
			token, err := h.auth.issueChallenge()
			if err != nil {
				t.Fatal(err)
			}
			r := PresharedRequest{Version: 1, Action: "start", User: "public-user", Session: strings.Repeat("01", 16), Challenge: token, Description: []byte(`{"fixture":true}`)}
			proof, err := presharedRequestProof(r, "public-http-fixture")
			if err != nil {
				t.Fatal(err)
			}
			r.Proof = base64.RawURLEncoding.EncodeToString(proof)
			scheme := "https"
			switch field {
			case "user":
				r.User = "other-user"
			case "session":
				r.Session = strings.Repeat("02", 16)
			case "action":
				r.Action = "prepare"
			case "proof":
				r.Proof = "invalid"
			case "description":
				r.Description = []byte(`{"fixture":false}`)
			case "null":
				r.Description = []byte(`{"fixture":null}`)
			case "plaintext":
				scheme = "http"
			}
			wire, _ := json.Marshal(r)
			request := httptest.NewRequest(http.MethodPost, scheme+"://fixture.example.test/preshared/"+r.Action, bytes.NewReader(wire))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			h.ServeHTTP(response, request)
			if response.Code != http.StatusNotFound || calls != 0 {
				t.Fatal("篡改或明文请求进入分发/激活")
			}
		})
	}
}
