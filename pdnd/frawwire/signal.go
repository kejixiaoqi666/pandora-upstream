// Package frawwire 提供 Fraw 两端共享的认证、信令和 WebRTC 承载。
package frawwire

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/aegispanel/nodeagent/internal/jsoncheck"
)

const (
	maxSignalBody = 128 << 10
	maxSignalSDP  = 96 << 10
)

var errSignal = errors.New("fraw 信令失败")

type SignalChallenge struct {
	Version   int    `json:"version"`
	Challenge string `json:"challenge"`
}

type SignalOffer struct {
	Version   int    `json:"version"`
	User      string `json:"user"`
	Challenge string `json:"challenge"`
	SDP       string `json:"sdp"`
	Proof     string `json:"proof"`
}

type SignalAnswer struct {
	Version int    `json:"version"`
	SDP     string `json:"sdp"`
}

// SignalHandler 不建立监听；外层 HTTP 宿主必须提供服务端身份验证、头部限时和请求限额。
// lookup 必须实时查询用户事实，accept 在调用期间再次检查身份/撤销并拥有会话资源。
// 认证之前与之后的名额分开（见 signal_admission.go）：inflight 只在认证通过后拿。
type SignalHandler struct {
	admission *signalAdmission
	lookup    func(string) (string, bool)
	accept    func(context.Context, string, string) (string, error)
	inflight  chan struct{}
}

func NewSignalHandler(lookup func(string) (string, bool), accept func(context.Context, string, string) (string, error)) *SignalHandler {
	return &SignalHandler{admission: newSignalAdmission(), lookup: lookup, accept: accept, inflight: make(chan struct{}, 32)}
}

// acquireInflight 拿一个认证之后的处理名额（建会话、预共享操作），拿不到返回 false。
func (h *SignalHandler) acquireInflight() (release func(), ok bool) {
	select {
	case h.inflight <- struct{}{}:
		return func() { <-h.inflight }, true
	default:
		return nil, false
	}
}

func NewSignalOffer(user, password, challenge, sdp string) (SignalOffer, error) {
	offer := SignalOffer{Version: 1, User: user, Challenge: challenge, SDP: sdp}
	if password == "" || !validSignalOffer(offer) {
		return SignalOffer{}, errSignal
	}
	proof, err := signalProof(offer, password)
	if err != nil {
		return SignalOffer{}, errSignal
	}
	offer.Proof = base64.RawURLEncoding.EncodeToString(proof)
	return offer, nil
}

func validSignalOffer(offer SignalOffer) bool {
	return offer.Version == 1 && len(offer.User) > 0 && len(offer.User) <= 256 && len(offer.SDP) > 0 && len(offer.SDP) <= maxSignalSDP && len(offer.Challenge) == 43
}

func signalProof(offer SignalOffer, password string) ([]byte, error) {
	challenge, err := base64.RawURLEncoding.DecodeString(offer.Challenge)
	if err != nil || len(challenge) != 32 {
		return nil, errSignal
	}
	key := sha256.Sum256([]byte(password))
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte("pandora/fraw/signal/v1\x00"))
	_, _ = mac.Write(challenge)
	userHash := sha256.Sum256([]byte(offer.User))
	sdpHash := sha256.Sum256([]byte(offer.SDP))
	_, _ = mac.Write(userHash[:])
	_, _ = mac.Write(sdpHash[:])
	return mac.Sum(nil), nil
}

func (h *SignalHandler) issueChallenge() (string, error) {
	return h.admission.issue(time.Now()), nil
}

type signalCredentialKey struct{}

// SignalCredentialMatches 将建立会话时的用户快照与刚完成认证的凭据绑定，防止重置口令竞态。
func SignalCredentialMatches(ctx context.Context, password string) bool {
	verified, ok := ctx.Value(signalCredentialKey{}).([32]byte)
	current := sha256.Sum256([]byte(password))
	return ok && hmac.Equal(verified[:], current[:])
}

func (h *SignalHandler) verifyOffer(offer SignalOffer) ([32]byte, bool) {
	if !validSignalOffer(offer) || h.lookup == nil {
		return [32]byte{}, false
	}
	now := time.Now()
	expires, fresh := h.admission.check(offer.Challenge, now)
	if !fresh {
		return [32]byte{}, false
	}
	password, active := h.lookup(offer.User)
	if !active || password == "" {
		return [32]byte{}, false
	}
	proof, err := base64.RawURLEncoding.DecodeString(offer.Proof)
	if err != nil || len(proof) != sha256.Size {
		return [32]byte{}, false
	}
	expected, err := signalProof(offer, password)
	if err != nil || !hmac.Equal(proof, expected) || !h.admission.consume(offer.Challenge, offer.User, expires, now) {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(password)), true
}

func decodeSignal(r *http.Request, value any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxSignalBody+1))
	if err != nil || len(body) > maxSignalBody {
		return errSignal
	}
	return decodeSignalBytes(body, value)
}

func decodeSignalBytes(body []byte, value any) error {
	if jsoncheck.Object(body) != nil {
		return errSignal
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(value) != nil {
		return errSignal
	}
	return nil
}

func (h *SignalHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	refuse := func() { http.NotFound(w, r) }
	if r.Method == http.MethodGet && r.URL.Path == "/signal" {
		h.serveWebSocket(w, r)
		return
	}
	if r.Method != http.MethodPost || r.URL.RawQuery != "" || r.URL.ForceQuery || r.TLS == nil || r.Header.Get("Content-Type") != "application/json" {
		refuse()
		return
	}
	release, ok := h.admission.slots.acquire(r.RemoteAddr)
	if !ok {
		refuse()
		return
	}
	defer release()
	var response any
	switch r.URL.Path {
	case "/challenge":
		var request struct {
			Version int `json:"version"`
		}
		if decodeSignal(r, &request) != nil || request.Version != 1 {
			refuse()
			return
		}
		token, err := h.issueChallenge()
		if err != nil {
			refuse()
			return
		}
		response = SignalChallenge{Version: 1, Challenge: token}
	case "/offer":
		var offer SignalOffer
		if decodeSignal(r, &offer) != nil || h.accept == nil {
			refuse()
			return
		}
		answer, err := h.answerOffer(r.Context(), offer, release)
		if err != nil {
			refuse()
			return
		}
		response = answer
	default:
		refuse()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}
