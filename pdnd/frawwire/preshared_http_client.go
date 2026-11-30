package frawwire

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"time"
)

func presharedOperation(ctx context.Context, client *http.Client, endpoint, user, password, session, action string, description []byte) (PresharedResponse, error) {
	var challenge SignalChallenge
	var response PresharedResponse
	if err := postSignal(ctx, client, endpoint, "/preshared/challenge", struct {
		Version int `json:"version"`
	}{1}, &challenge); err != nil || challenge.Version != 1 {
		return response, errSignal
	}
	request := PresharedRequest{Version: 1, Action: action, User: user, Challenge: challenge.Challenge, Session: session, Description: description}
	proof, err := presharedRequestProof(request, password)
	if err != nil {
		return response, errSignal
	}
	request.Proof = base64.RawURLEncoding.EncodeToString(proof)
	if err := postSignal(ctx, client, endpoint, "/preshared/"+action, request, &response); err != nil || response.Version != 1 {
		return response, errSignal
	}
	return response, nil
}

// ConnectPreshared从已验证HTTPS提前取得完整参数，再准备本地socket并激活；不交换SDP。
// 有效期与一次性消费由描述/准备表共同约束；失败不回退动态信令。
func watchPreshared(ctx context.Context, client *http.Client, endpoint, user, password, session string) (bool, error) {
	response, err := presharedOperation(ctx, client, endpoint, user, password, session, "watch", nil)
	if err != nil {
		return true, err
	}
	return response.Closed, nil
}

func monitorPreshared(ctx context.Context, peer *Peer, client *http.Client, endpoint, user, password, session string) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-peer.Done():
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			watchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			closed, err := watchPreshared(watchCtx, client, endpoint, user, password, session)
			cancel()
			if err != nil || closed {
				_ = peer.Close()
				return
			}
		}
	}
}

func ConnectPreshared(parent, request context.Context, client *http.Client, endpoint, user, password, session string, opts PeerOptions) (*Peer, error) {
	if parent == nil || request == nil || parent.Err() != nil || request.Err() != nil || opts.Network == nil || opts.AllowIP == nil || opts.AllowRemoteIP == nil {
		return nil, errSignal
	}
	request, stopRequest := context.WithTimeout(request, 15*time.Second)
	defer stopRequest()
	response, err := presharedOperation(request, client, endpoint, user, password, session, "prepare", nil)
	if err != nil {
		return nil, fmt.Errorf("fraw prepare: %w", err)
	}
	params, err := DecodePreshared(response.Description, password, time.Now(), opts.AllowRemoteIP)
	if err != nil || params.User != user || params.Session != session || params.Role != "controlled" {
		return nil, fmt.Errorf("fraw description: %w", errSignal)
	}
	local, err := PreparePreshared(parent, PresharedOptions{
		PeerOptions: opts, Scope: params.Scope, User: user, Session: session,
		Role: "controlling", Password: password, Lifetime: time.Minute,
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(request)
	defer cancel()
	stop := context.AfterFunc(parent, cancel)
	defer stop()
	done := make(chan error, 1)
	go func() {
		response, err := presharedOperation(ctx, client, endpoint, user, password, session, "start", local.Description())
		if err == nil && len(response.Description) != 0 {
			err = errSignal
		}
		if err != nil {
			cancel()
		}
		done <- err
	}()
	err = local.Start(ctx, response.Description)
	if err != nil {
		cancel()
	}
	remoteErr := <-done
	if err != nil || remoteErr != nil {
		_ = local.Close()
		return nil, fmt.Errorf("fraw activation: local=%v remote=%v: %w", err, remoteErr, errSignal)
	}
	go monitorPreshared(parent, local.Peer(), client, endpoint, user, password, session)
	return local.Peer(), nil
}
