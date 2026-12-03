package frawwire

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

// 挑战无状态：发多少都不留状态；过期、篡改、别的入站发的都不认；证明不对不消耗挑战；同一挑战并发只认一次。
func TestSignalChallengeStatelessExpiredAndSingleUse(t *testing.T) {
	lookup := func(string) (string, bool) { return "public-password-fixture", true }
	h := NewSignalHandler(lookup, func(context.Context, string, string) (string, error) { return "answer", nil })
	for range 4096 {
		if _, err := h.issueChallenge(); err != nil {
			t.Fatal(err)
		}
	}
	if len(h.admission.used) != 0 {
		t.Fatal("发挑战留下了状态")
	}
	offerWith := func(token string) SignalOffer {
		offer, err := NewSignalOffer("public-user-fixture", "public-password-fixture", token, "offer")
		if err != nil {
			t.Fatal(err)
		}
		return offer
	}
	expired := h.admission.issue(time.Now().Add(-31 * time.Second))
	foreign, _ := NewSignalHandler(lookup, nil).issueChallenge()
	tampered, _ := h.issueChallenge()
	raw, _ := base64.RawURLEncoding.DecodeString(tampered)
	raw[0] ^= 1
	tampered = base64.RawURLEncoding.EncodeToString(raw)
	for name, token := range map[string]string{"过期": expired, "别的入站": foreign, "篡改": tampered} {
		if _, ok := h.verifyOffer(offerWith(token)); ok {
			t.Fatalf("%s的挑战被接受", name)
		}
	}
	token, _ := h.issueChallenge()
	bad := offerWith(token)
	bad.Proof = base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	if _, ok := h.verifyOffer(bad); ok || len(h.admission.used) != 0 {
		t.Fatal("证明不对的报价消耗了挑战或被接受")
	}
	offer := offerWith(token)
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

// 核对时没过期、记账前已到期的挑战不收：它的使用记录可能已被别的请求当过期项清掉，收下就是重放。
func TestSignalConsumeRechecksExpiryUnderLock(t *testing.T) {
	h := NewSignalHandler(func(string) (string, bool) { return "public-password-fixture", true }, nil)
	issuedAt := time.Now().Add(-signalChallengeTTL - time.Second)
	token := h.admission.issue(issuedAt)
	expires, ok := h.admission.check(token, issuedAt)
	if !ok {
		t.Fatal("构造错了：按发出时刻核对应通过")
	}
	if h.admission.consume(token, "public-user-fixture", expires, issuedAt) {
		t.Fatal("已到期的挑战被记账接受")
	}
}

// 用过的挑战按用户限额：一个用户用满只拒他自己，到期后恢复。
func TestSignalUsedChallengesPerUser(t *testing.T) {
	h := NewSignalHandler(func(string) (string, bool) { return "public-password-fixture", true }, nil)
	now := time.Now()
	for range maxUsedChallengesPerUser {
		token := h.admission.issue(now)
		expires, ok := h.admission.check(token, now)
		if !ok || !h.admission.consume(token, "busy-user", expires, now) {
			t.Fatal("份额内被拒")
		}
	}
	verify := func(user string) bool {
		token, _ := h.issueChallenge()
		offer, err := NewSignalOffer(user, "public-password-fixture", token, "offer")
		if err != nil {
			t.Fatal(err)
		}
		_, ok := h.verifyOffer(offer)
		return ok
	}
	if verify("busy-user") {
		t.Fatal("用满份额的用户仍被接受")
	}
	if !verify("other-user") {
		t.Fatal("别的用户被拒")
	}
	later := now.Add(signalChallengeTTL + time.Second)
	token := h.admission.issue(later)
	expires, _ := h.admission.check(token, later)
	if !h.admission.consume(token, "busy-user", expires, later) || len(h.admission.used) != 1 || h.admission.userUsed["busy-user"] != 1 {
		t.Fatalf("到期后没恢复: %d 条、%v", len(h.admission.used), h.admission.userUsed)
	}
}

// 认证之前按来源占名额：一个来源占满只拒这个来源；认证之后的 inflight 全被占着时，发挑战照常。
// 原来 32 个只发请求头的连接占满 inflight，所有人的 /challenge 都回 404。
func TestSignalPreauthSlotsPerSource(t *testing.T) {
	h := NewSignalHandler(func(string) (string, bool) { return "public-password-fixture", true }, nil)
	challenge := func(remote string) int {
		request := httptest.NewRequest(http.MethodPost, "https://signal.example.test/challenge", strings.NewReader(`{"version":1}`))
		request.Header.Set("Content-Type", "application/json")
		request.RemoteAddr = remote
		response := httptest.NewRecorder()
		h.ServeHTTP(response, request)
		return response.Code
	}
	for range cap(h.inflight) {
		if _, ok := h.acquireInflight(); !ok {
			t.Fatal("inflight 拿不到")
		}
	}
	if challenge("192.0.2.1:1000") != http.StatusOK {
		t.Fatal("认证之后的名额满了，发挑战跟着失败")
	}
	for i := range maxSignalPreauthPerSource {
		if _, ok := h.admission.slots.acquire(fmt.Sprintf("[2001:db8::%x]:443", i+1)); !ok {
			t.Fatal("同源名额不足")
		}
	}
	if challenge("[2001:db8::ffff]:443") != http.StatusNotFound {
		t.Fatal("同一 /64 超出名额仍被处理")
	}
	if challenge("[2001:db8:1::1]:443") != http.StatusOK {
		t.Fatal("别的来源被拒")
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
