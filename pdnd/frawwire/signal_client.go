package frawwire

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
)

func postSignal(ctx context.Context, client *http.Client, endpoint, path string, input, output any) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || client == nil || client.Transport == nil {
		return errSignal
	}
	private := *client
	private.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	b, err := json.Marshal(input)
	if err != nil || len(b) > maxSignalBody {
		return errSignal
	}
	u.Path = path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(b))
	if err != nil {
		return errSignal
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := private.Do(req)
	if err != nil {
		return errSignal
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxSignalBody+1))
	if err != nil || response.StatusCode != http.StatusOK || len(body) > maxSignalBody {
		return errSignal
	}
	return decodeSignalBytes(body, output)
}

// ExchangeSignal 只接受 HTTPS，传入的专用 Client 必须校验证书或钉扎并禁用自动重定向。
// 不使用缺省 HTTP Client，信令的 DNS/socket 保护由调用方 Transport 拥有。
func ExchangeSignal(ctx context.Context, client *http.Client, endpoint, user, password, sdp string) (string, error) {
	post := func(path string, input, output any) error {
		return postSignal(ctx, client, endpoint, path, input, output)
	}
	var challenge SignalChallenge
	if err := post("/challenge", struct {
		Version int `json:"version"`
	}{1}, &challenge); err != nil || challenge.Version != 1 {
		return "", errSignal
	}
	offer, err := NewSignalOffer(user, password, challenge.Challenge, sdp)
	if err != nil {
		return "", err
	}
	var answer SignalAnswer
	if err := post("/offer", offer, &answer); err != nil || answer.Version != 1 || len(answer.SDP) == 0 || len(answer.SDP) > maxSignalSDP {
		return "", errSignal
	}
	return answer.SDP, nil
}
