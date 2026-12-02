package frawwire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/transport/v5/stdnet"
	"github.com/pion/webrtc/v4"
)

// 本探针验证不交换SDP时仍需要完整ICE/DTLS/SCTP参数，不代替预共享分发与用户授权。
type presharedProbeParameters struct {
	Candidates []webrtc.ICECandidate   `json:"candidates"`
	ICE        webrtc.ICEParameters    `json:"ice"`
	DTLS       webrtc.DTLSParameters   `json:"dtls"`
	SCTP       webrtc.SCTPCapabilities `json:"sctp"`
}

type presharedProbe struct {
	api      *webrtc.API
	gatherer *webrtc.ICEGatherer
	ice      *webrtc.ICETransport
	dtls     *webrtc.DTLSTransport
	sctp     *webrtc.SCTPTransport
}

func newPresharedProbe(t *testing.T) (*presharedProbe, presharedProbeParameters) {
	t.Helper()
	network, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	var settings webrtc.SettingEngine
	settings.SetNet(network)
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetRemoteIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	settings.SetICETimeouts(time.Second, time.Second, 100*time.Millisecond)
	settings.SetSCTPMaxReceiveBufferSize(1 << 20)
	settings.SetSCTPMaxMessageSize(16384)
	api := webrtc.NewAPI(webrtc.WithSettingEngine(settings))
	gatherer, err := api.NewICEGatherer(webrtc.ICEGatherOptions{})
	if err != nil {
		t.Fatal(err)
	}
	transport := api.NewICETransport(gatherer)
	dtls, err := api.NewDTLSTransport(transport, nil)
	if err != nil {
		_ = transport.Stop()
		t.Fatal(err)
	}
	sctp := api.NewSCTPTransport(dtls)
	p := &presharedProbe{api: api, gatherer: gatherer, ice: transport, dtls: dtls, sctp: sctp}
	t.Cleanup(func() { _ = sctp.Stop(); _ = dtls.Stop(); _ = transport.Stop(); _ = gatherer.Close() })
	gathered := make(chan struct{})
	gatherer.OnLocalCandidate(func(candidate *webrtc.ICECandidate) {
		if candidate == nil {
			close(gathered)
		}
	})
	if err := gatherer.Gather(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gathered:
	case <-time.After(3 * time.Second):
		t.Fatal("预共享候选收集超时")
	}
	var params presharedProbeParameters
	params.Candidates, err = gatherer.GetLocalCandidates()
	if err != nil || len(params.Candidates) == 0 {
		t.Fatal("预共享候选为空：", err)
	}
	params.ICE, err = gatherer.GetLocalParameters()
	if err != nil {
		t.Fatal(err)
	}
	params.DTLS, err = dtls.GetLocalParameters()
	if err != nil {
		t.Fatal(err)
	}
	params.SCTP = sctp.GetCapabilities()
	// 只使用序列化后可公开交换的字段，不能偷偷依赖同进程内部指针或未导出的参数。
	wire, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	params = presharedProbeParameters{}
	if err := json.Unmarshal(wire, &params); err != nil {
		t.Fatal(err)
	}
	return p, params
}

func (p *presharedProbe) start(ctx context.Context, remote presharedProbeParameters, controlling bool) error {
	if err := p.ice.SetRemoteCandidates(remote.Candidates); err != nil {
		return err
	}
	role := webrtc.ICERoleControlled
	if controlling {
		role = webrtc.ICERoleControlling
	}
	if err := p.ice.StartContext(ctx, nil, remote.ICE, &role); err != nil {
		return err
	}
	if err := p.dtls.StartContext(ctx, remote.DTLS); err != nil {
		return err
	}
	return p.sctp.StartContext(ctx, remote.SCTP)
}

func TestPresharedProbeCompleteParametersDataChannel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	left, leftParams := newPresharedProbe(t)
	right, rightParams := newPresharedProbe(t)
	if leftParams.ICE.UsernameFragment == rightParams.ICE.UsernameFragment || leftParams.ICE.Password == rightParams.ICE.Password {
		t.Fatal("不同会话复用了ICE凭据")
	}
	// DTLS角色显式互补，不依赖SDP offer/answer的隐式推导。
	leftParams.DTLS.Role, rightParams.DTLS.Role = webrtc.DTLSRoleClient, webrtc.DTLSRoleServer
	opened := make(chan *webrtc.DataChannel, 1)
	right.sctp.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() != "stream" || dc.Protocol() != channelProtocol || !dc.Ordered() {
			t.Error("预共享通道参数不一致")
			return
		}
		dc.OnMessage(func(message webrtc.DataChannelMessage) { _ = dc.Send(message.Data) })
	})
	done := make(chan error, 2)
	go func() { done <- left.start(ctx, rightParams, true) }()
	go func() { done <- right.start(ctx, leftParams, false) }()
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("预共享ICE/DTLS/SCTP启动超时")
		}
	}
	id := uint16(0)
	dc, err := left.api.NewDataChannel(left.sctp, &webrtc.DataChannelParameters{Label: "stream", Protocol: channelProtocol, ID: &id, Ordered: true})
	if err != nil {
		t.Fatal(err)
	}
	dc.OnOpen(func() { opened <- dc })
	received := make(chan []byte, 1)
	dc.OnMessage(func(message webrtc.DataChannelMessage) { received <- bytes.Clone(message.Data) })
	select {
	case <-opened:
	case <-ctx.Done():
		t.Fatal("预共享DataChannel未建立")
	}
	payload := bytes.Repeat([]byte("public-preshared-fixture"), 500)
	if err := dc.Send(payload); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-received:
		if !bytes.Equal(got, payload) {
			t.Fatal("预共享DataChannel字节不一致")
		}
	case <-ctx.Done():
		t.Fatal("预共享DataChannel未收到回声")
	}
}

func TestPresharedProbeRejectsFingerprintAndCanceledICE(t *testing.T) {
	t.Run("fingerprint", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		left, leftParams := newPresharedProbe(t)
		right, rightParams := newPresharedProbe(t)
		leftParams.DTLS.Role, rightParams.DTLS.Role = webrtc.DTLSRoleClient, webrtc.DTLSRoleServer
		rightParams.DTLS.Fingerprints[0].Value = strings.TrimSuffix(strings.Repeat("00:", 32), ":")
		done := make(chan error, 2)
		go func() { done <- left.start(ctx, rightParams, true) }()
		go func() { done <- right.start(ctx, leftParams, false) }()
		failed := false
		for range 2 {
			select {
			case err := <-done:
				if err != nil {
					failed = true
				}
			case <-ctx.Done():
				t.Fatal("错指纹只等到超时，未得到验证失败")
			}
		}
		if !failed {
			t.Fatal("错误DTLS指纹被接受")
		}
	})
	t.Run("cancel", func(t *testing.T) {
		peer, params := newPresharedProbe(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := peer.start(ctx, params, true); !errors.Is(err, context.Canceled) {
			t.Fatalf("预共享ICE取消=%v", err)
		}
	})
}
