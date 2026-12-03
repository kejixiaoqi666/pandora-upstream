package frawwire

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
)

const signalWebSocketProtocol = "pandora-fraw-signal/1"

// answerOffer 核对报价；通过后先归还认证前的名额（preauthDone），再拿认证后的 inflight 建会话。
func (h *SignalHandler) answerOffer(parent context.Context, offer SignalOffer, preauthDone func()) (SignalAnswer, error) {
	credential, verified := h.verifyOffer(offer)
	if !verified || h.accept == nil {
		return SignalAnswer{}, errSignal
	}
	preauthDone()
	release, ok := h.acquireInflight()
	if !ok {
		return SignalAnswer{}, errSignal
	}
	defer release()
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, signalCredentialKey{}, credential)
	sdp, err := h.accept(ctx, offer.User, offer.SDP)
	if err != nil || ctx.Err() != nil || len(sdp) == 0 || len(sdp) > maxSignalSDP {
		return SignalAnswer{}, errSignal
	}
	return SignalAnswer{Version: 1, SDP: sdp}, nil
}

// WebSocket 只运送同一挑战/完整SDP契约，不隐式打开 trickle ICE 或永久控制流。
func (h *SignalHandler) serveWebSocket(w http.ResponseWriter, r *http.Request) {
	protocolOffered := false
	for _, value := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, token := range strings.Split(value, ",") {
			if strings.TrimSpace(token) == signalWebSocketProtocol {
				protocolOffered = true
			}
		}
	}
	if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery || !protocolOffered {
		http.NotFound(w, r)
		return
	}
	release, ok := h.admission.slots.acquire(r.RemoteAddr)
	if !ok {
		http.NotFound(w, r)
		return
	}
	defer release()
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{signalWebSocketProtocol}})
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(maxSignalBody)
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	// 认证之前（问候、挑战、报价）另限 signalPreauthReadTimeout，慢慢发不能把名额占满 15 秒。
	preauth, cancelPreauth := context.WithTimeout(ctx, signalPreauthReadTimeout)
	defer cancelPreauth()
	var hello struct {
		Version int `json:"version"`
	}
	if readSignalWebSocket(preauth, conn, &hello) != nil || hello.Version != 1 {
		return
	}
	token, err := h.issueChallenge()
	if err != nil || writeSignalWebSocket(preauth, conn, SignalChallenge{Version: 1, Challenge: token}) != nil {
		return
	}
	var offer SignalOffer
	if readSignalWebSocket(preauth, conn, &offer) != nil {
		return
	}
	answer, err := h.answerOffer(ctx, offer, release)
	if err != nil {
		return
	}
	_ = writeSignalWebSocket(ctx, conn, answer)
}

func readSignalWebSocket(ctx context.Context, conn *websocket.Conn, value any) error {
	typ, body, err := conn.Read(ctx)
	if err != nil || typ != websocket.MessageText || len(body) > maxSignalBody {
		return errSignal
	}
	return decodeSignalBytes(body, value)
}

func writeSignalWebSocket(ctx context.Context, conn *websocket.Conn, value any) error {
	body, err := json.Marshal(value)
	if err != nil || len(body) > maxSignalBody {
		return errSignal
	}
	return conn.Write(ctx, websocket.MessageText, body)
}

// ExchangeSignalWebSocket 复用显式HTTP Transport的证书与网络保护，不允许重定向。
func ExchangeSignalWebSocket(ctx context.Context, client *http.Client, endpoint, user, password, sdp string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || client == nil || client.Transport == nil {
		return "", errSignal
	}
	private := *client
	private.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	u.Scheme, u.Path = "wss", "/signal"
	conn, response, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{HTTPClient: &private, Subprotocols: []string{signalWebSocketProtocol}})
	// 库在成功时接管并清空Body，失败时可能返回只读的错误响应。
	if response != nil && response.Body != nil {
		defer response.Body.Close()
	}
	if err != nil {
		return "", errSignal
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(maxSignalBody)
	if conn.Subprotocol() != signalWebSocketProtocol || writeSignalWebSocket(ctx, conn, struct {
		Version int `json:"version"`
	}{1}) != nil {
		return "", errSignal
	}
	var challenge SignalChallenge
	if readSignalWebSocket(ctx, conn, &challenge) != nil || challenge.Version != 1 {
		return "", errSignal
	}
	offer, err := NewSignalOffer(user, password, challenge.Challenge, sdp)
	if err != nil || writeSignalWebSocket(ctx, conn, offer) != nil {
		return "", errSignal
	}
	var answer SignalAnswer
	if readSignalWebSocket(ctx, conn, &answer) != nil || answer.Version != 1 || len(answer.SDP) == 0 || len(answer.SDP) > maxSignalSDP {
		return "", errSignal
	}
	return answer.SDP, nil
}
