package frawwire

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSignalAuthenticatedTLSAndReplay(t *testing.T) {
	var calls atomic.Int32
	handler := NewSignalHandler(func(user string) (string, bool) {
		return "public-password-fixture", user == "public-user-fixture"
	}, func(_ context.Context, user, offer string) (string, error) {
		calls.Add(1)
		if user != "public-user-fixture" || offer != "public-sdp-fixture" {
			t.Error("信令身份或 SDP 被改变")
		}
		return "public-answer-fixture", nil
	})
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	client := server.Client()
	post := func(path string, body any) (int, []byte) {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Post(server.URL+path, "application/json", bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		payload, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, payload
	}
	status, body := post("/challenge", map[string]any{"version": 1})
	if status != http.StatusOK {
		t.Fatalf("challenge status=%d", status)
	}
	var challenge SignalChallenge
	if err := json.Unmarshal(body, &challenge); err != nil {
		t.Fatal(err)
	}
	offer, err := NewSignalOffer("public-user-fixture", "public-password-fixture", challenge.Challenge, "public-sdp-fixture")
	if err != nil {
		t.Fatal(err)
	}
	status, body = post("/offer", offer)
	if status != http.StatusOK || !bytes.Contains(body, []byte("public-answer-fixture")) {
		t.Fatalf("answer status=%d body=%s", status, body)
	}
	status, _ = post("/offer", offer)
	if status != http.StatusNotFound || calls.Load() != 1 {
		t.Fatalf("重放 status=%d calls=%d", status, calls.Load())
	}
}

func TestSignalRejectsChangedProofAndRevokedUser(t *testing.T) {
	for _, changed := range []string{"password", "user", "sdp", "revoked"} {
		t.Run(changed, func(t *testing.T) {
			var valid atomic.Bool
			valid.Store(true)
			var calls atomic.Int32
			h := NewSignalHandler(func(user string) (string, bool) {
				return "public-password-fixture", valid.Load() && user == "public-user-fixture"
			}, func(context.Context, string, string) (string, error) { calls.Add(1); return "answer", nil })
			token, err := h.issueChallenge()
			if err != nil {
				t.Fatal(err)
			}
			offer, err := NewSignalOffer("public-user-fixture", "public-password-fixture", token, "offer")
			if err != nil {
				t.Fatal(err)
			}
			switch changed {
			case "password":
				offer.Proof = "invalid"
			case "user":
				offer.User = "other"
			case "sdp":
				offer.SDP = "changed"
			case "revoked":
				valid.Store(false)
			}
			b, _ := json.Marshal(offer)
			response := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "https://signal.example.test/offer", bytes.NewReader(b))
			request.Header.Set("Content-Type", "application/json")
			h.ServeHTTP(response, request)
			if response.Code != http.StatusNotFound || calls.Load() != 0 {
				t.Fatal("无效信令触发建会话")
			}
			if bytes.Contains(response.Body.Bytes(), []byte("public-password-fixture")) {
				t.Fatal("信令响应包含凭据")
			}
		})
	}
}

func TestSignalChallengeBoundedExpiredAndConcurrent(t *testing.T) {
	h := NewSignalHandler(func(string) (string, bool) { return "public-password-fixture", true }, func(context.Context, string, string) (string, error) { return "answer", nil })
	for range maxSignalChallenges {
		if _, err := h.issueChallenge(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.issueChallenge(); err == nil {
		t.Fatal("挑战表未限制容量")
	}
	h.mu.Lock()
	for k := range h.challenges {
		h.challenges[k] = time.Now().Add(-time.Minute)
	}
	h.mu.Unlock()
	token, err := h.issueChallenge()
	if err != nil {
		t.Fatal("过期挑战未回收")
	}
	offer, err := NewSignalOffer("public-user-fixture", "public-password-fixture", token, "offer")
	if err != nil {
		t.Fatal(err)
	}
	var accepted atomic.Int32
	var workers sync.WaitGroup
	for range 16 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if _, ok := h.verifyOffer(offer); ok {
				accepted.Add(1)
			}
		}()
	}
	workers.Wait()
	if accepted.Load() != 1 {
		t.Fatalf("同挑战接受%d次", accepted.Load())
	}
}

func TestSignalRejectsMalformedJSON(t *testing.T) {
	h := NewSignalHandler(nil, nil)
	for _, body := range []string{`{"version":1,"version":1}`, `{"version":1,"unknown":true}`, `{"version":1.5}`, `{"version":2}`, `{"version":1} {"version":1}`} {
		w := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "https://signal.example.test/challenge", bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(w, request)
		if w.Code == http.StatusOK {
			t.Fatalf("畸形信令被接受：%s", body)
		}
	}
}
