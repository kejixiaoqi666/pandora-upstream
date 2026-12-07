package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type liveSess struct {
	mu     sync.Mutex
	user   UserSpec
	token  string
	client *http.Client
}

func newClient(withJar bool) *http.Client {
	tr := &http.Transport{
		MaxIdleConns:        256,
		MaxIdleConnsPerHost: 128,
		IdleConnTimeout:     60 * time.Second,
	}
	c := &http.Client{
		Transport: tr,
		Timeout:   20 * time.Second,
	}
	if withJar {
		jar, _ := cookiejar.New(nil)
		c.Jar = jar
	}
	return c
}

func doLogin(s *liveSess, base string) error {
	body := fmt.Sprintf(`{"email":%q,"password":%q}`, s.user.Email, s.user.Password)
	req, _ := http.NewRequest(http.MethodPost, base+"/v1/auth/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status=%d body=%s", resp.StatusCode, trunc(string(b), 120))
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.AccessToken == "" {
		return fmt.Errorf("missing access_token: %s", trunc(string(b), 120))
	}
	s.token = out.AccessToken
	return nil
}

func runRenewAndEpay(ctx context.Context, base string, s *liveSess, epayCode, epayKey string, seq int64) (bool, string) {
	doPost := func(path, payload, idem string) (int, []byte, error) {
		for attempt := 0; attempt < 2; attempt++ {
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewBufferString(payload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+s.token)
			if idem != "" {
				req.Header.Set("Idempotency-Key", idem)
			}
			resp, err := s.client.Do(req)
			if err != nil {
				return 0, nil, err
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
				if err := doLogin(s, base); err != nil {
					return resp.StatusCode, b, nil
				}
				continue
			}
			return resp.StatusCode, b, nil
		}
		return 0, nil, fmt.Errorf("unreachable")
	}

	idem := fmt.Sprintf("soak-renew-%d-%d", time.Now().UnixNano(), seq)
	st, body, err := doPost("/v1/me/subscriptions/"+s.user.SubID+"/renew", `{"price_id":"","use_balance":0}`, idem)
	if err != nil {
		return false, "renew err: " + err.Error()
	}
	if st != http.StatusCreated {
		return false, fmt.Sprintf("renew status=%d body=%s", st, trunc(string(body), 120))
	}
	var renewOut struct {
		OrderID string `json:"order_id"`
	}
	if err := json.Unmarshal(body, &renewOut); err != nil || renewOut.OrderID == "" {
		return false, "renew missing order_id"
	}

	payPayload := fmt.Sprintf(`{"provider":%q,"method":"alipay"}`, epayCode)
	st, body, err = doPost("/v1/orders/"+renewOut.OrderID+"/pay", payPayload, "")
	if err != nil {
		return false, "pay err: " + err.Error()
	}
	if st != http.StatusCreated {
		return false, fmt.Sprintf("pay status=%d body=%s", st, trunc(string(body), 120))
	}
	var payOut struct {
		RedirectURL string `json:"redirect_url"`
	}
	if err := json.Unmarshal(body, &payOut); err != nil || payOut.RedirectURL == "" {
		return false, "pay missing redirect_url"
	}
	u, err := url.Parse(payOut.RedirectURL)
	if err != nil {
		return false, "parse redirect_url: " + err.Error()
	}
	q := u.Query()
	params := map[string]string{
		"pid":          q.Get("pid"),
		"trade_no":     fmt.Sprintf("SOAK-%d-%d", time.Now().UnixNano(), seq),
		"out_trade_no": q.Get("out_trade_no"),
		"type":         "alipay",
		"money":        q.Get("money"),
		"trade_status": "TRADE_SUCCESS",
	}
	keys := make([]string, 0, len(params))
	for k, v := range params {
		if v != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var signBuf strings.Builder
	var qs url.Values = make(url.Values)
	for i, k := range keys {
		if i > 0 {
			signBuf.WriteByte('&')
		}
		signBuf.WriteString(k)
		signBuf.WriteByte('=')
		signBuf.WriteString(params[k])
		qs.Set(k, params[k])
	}
	signBuf.WriteString(epayKey)
	h := md5.Sum([]byte(signBuf.String()))
	qs.Set("sign", hex.EncodeToString(h[:]))
	qs.Set("sign_type", "MD5")

	whURL := base + "/v1/webhooks/payments/" + url.PathEscape(epayCode) + "?" + qs.Encode()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, whURL, nil)
	resp, err := s.client.Do(req)
	if err != nil {
		return false, "webhook err: " + err.Error()
	}
	wb, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(wb)) != "success" {
		return false, fmt.Sprintf("webhook status=%d body=%s", resp.StatusCode, trunc(string(wb), 120))
	}
	return true, ""
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "[soakload FATAL] "+format+"\n", args...)
	os.Exit(1)
}
