package frawwire

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"time"

	"github.com/aegispanel/nodeagent/internal/jsoncheck"
)

// PresharedRequest认证具体操作与完整描述；不借用动态SDP消息或长期共享ICE口令。
// prepare固定签发60秒的controlled描述，start提交同session的controlling描述。
type PresharedRequest struct {
	Version     int             `json:"version"`
	Action      string          `json:"action"`
	User        string          `json:"user"`
	Challenge   string          `json:"challenge"`
	Session     string          `json:"session"`
	Description json.RawMessage `json:"description,omitempty"`
	Proof       string          `json:"proof"`
}

type PresharedResponse struct {
	Version     int             `json:"version"`
	Description json.RawMessage `json:"description,omitempty"`
	Closed      bool            `json:"closed,omitempty"`
}

func presharedRequestProof(request PresharedRequest, password string) ([]byte, error) {
	if request.Version != 1 || request.User == "" || len(request.User) > 256 || !validPresharedID(request.Session) || (request.Action != "prepare" && request.Action != "start" && request.Action != "watch") {
		return nil, errSignal
	}
	challenge, err := base64.RawURLEncoding.DecodeString(request.Challenge)
	if err != nil || len(challenge) != 32 || password == "" {
		return nil, errSignal
	}
	if (request.Action == "prepare" || request.Action == "watch") && len(request.Description) != 0 || request.Action == "start" && (len(request.Description) == 0 || len(request.Description) > 16<<10 || jsoncheck.ObjectNoNull(request.Description) != nil) {
		return nil, errSignal
	}
	request.Proof = ""
	wire, err := json.Marshal(request)
	if err != nil {
		return nil, errSignal
	}
	key := sha256.Sum256([]byte(password))
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte("pandora/fraw/preshared-request/v1\x00"))
	_, _ = mac.Write(wire)
	return mac.Sum(nil), nil
}

// PresharedHandler不建立监听；宿主提供TLS、真实socket来源、用户撤销和统一活动预算。
// 两次操作各用一次挑战，prepare不启动ICE，start才消费准备对象并启动握手。
type PresharedHandler struct {
	auth    *SignalHandler
	prepare func(context.Context, string, string) ([]byte, error)
	start   func(context.Context, string, string, []byte) error
	watch   func(context.Context, string, string) (bool, error)
}

func NewPresharedHandler(lookup func(string) (string, bool), prepare func(context.Context, string, string) ([]byte, error), start func(context.Context, string, string, []byte) error) *PresharedHandler {
	return &PresharedHandler{auth: NewSignalHandler(lookup, nil), prepare: prepare, start: start}
}

func (h *PresharedHandler) SetWatch(watch func(context.Context, string, string) (bool, error)) {
	h.watch = watch
}

func (h *PresharedHandler) verify(request PresharedRequest) (contextCredential [32]byte, valid bool) {
	now := time.Now()
	expires, fresh := h.auth.admission.check(request.Challenge, now)
	if !fresh || h.auth.lookup == nil {
		return [32]byte{}, false
	}
	password, active := h.auth.lookup(request.User)
	if !active {
		return [32]byte{}, false
	}
	expected, err := presharedRequestProof(request, password)
	proof, decodeErr := base64.RawURLEncoding.DecodeString(request.Proof)
	if err != nil || decodeErr != nil || !hmac.Equal(expected, proof) || !h.auth.admission.consume(request.Challenge, request.User, expires, now) {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(password)), true
}

func (h *PresharedHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	refuse := func() { http.NotFound(w, r) }
	if r.TLS == nil || r.Method != http.MethodPost || r.URL.RawQuery != "" || r.URL.ForceQuery || r.Header.Get("Content-Type") != "application/json" {
		refuse()
		return
	}
	preauthDone, ok := h.auth.admission.slots.acquire(r.RemoteAddr)
	if !ok {
		refuse()
		return
	}
	defer preauthDone()
	if r.URL.Path == "/preshared/challenge" {
		var request struct {
			Version int `json:"version"`
		}
		if decodeSignal(r, &request) != nil || request.Version != 1 {
			refuse()
			return
		}
		token, err := h.auth.issueChallenge()
		if err != nil {
			refuse()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(SignalChallenge{Version: 1, Challenge: token})
		return
	}
	var request PresharedRequest
	if decodeSignal(r, &request) != nil || r.URL.Path != "/preshared/"+request.Action {
		refuse()
		return
	}
	credential, valid := h.verify(request)
	if !valid {
		refuse()
		return
	}
	preauthDone()
	release, ok := h.auth.acquireInflight()
	if !ok {
		refuse()
		return
	}
	defer release()
	ctx := context.WithValue(r.Context(), signalCredentialKey{}, credential)
	response := PresharedResponse{Version: 1}
	switch request.Action {
	case "prepare":
		if h.prepare == nil {
			refuse()
			return
		}
		wire, err := h.prepare(ctx, request.User, request.Session)
		if err != nil {
			refuse()
			return
		}
		response.Description = wire
	case "start":
		if h.start == nil || h.start(ctx, request.User, request.Session, request.Description) != nil {
			refuse()
			return
		}
	case "watch":
		if h.watch == nil {
			refuse()
			return
		}
		closed, err := h.watch(ctx, request.User, request.Session)
		if err != nil {
			refuse()
			return
		}
		response.Closed = closed
	default:
		refuse()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}
