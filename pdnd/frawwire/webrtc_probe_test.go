package frawwire

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/rtp"
	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
	"github.com/pion/webrtc/v4"
)

// 此探针只验证标准 WebRTC 层，不代表 Fraw 认证、媒体编解码或代理已完成。
type probeNetwork struct {
	transport.Net
	opened atomic.Int32
	deny   bool
}

func (n *probeNetwork) ListenUDP(network string, addr *net.UDPAddr) (transport.UDPConn, error) {
	n.opened.Add(1)
	if n.deny {
		return nil, errors.New("测试网络拒绝创建 socket")
	}
	return n.Net.ListenUDP(network, addr)
}

func probePeer(t *testing.T, deny bool) (*webrtc.PeerConnection, *probeNetwork) {
	t.Helper()
	base, err := stdnet.NewNet()
	if err != nil {
		t.Fatal(err)
	}
	network := &probeNetwork{Net: base, deny: deny}
	var settings webrtc.SettingEngine
	settings.SetNet(network)
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	settings.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	settings.SetICETimeouts(time.Second, time.Second, 100*time.Millisecond)
	peer, err := webrtc.NewAPI(webrtc.WithSettingEngine(settings)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := peer.Close(); err != nil {
			t.Error(err)
		}
	})
	return peer, network
}

func probeDescription(t *testing.T, peer *webrtc.PeerConnection, offer bool) webrtc.SessionDescription {
	t.Helper()
	var desc webrtc.SessionDescription
	var err error
	if offer {
		desc, err = peer.CreateOffer(nil)
	} else {
		desc, err = peer.CreateAnswer(nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	done := webrtc.GatheringCompletePromise(peer)
	if err := peer.SetLocalDescription(desc); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("回环候选收集超时")
	}
	return *peer.LocalDescription()
}

func probeConnect(t *testing.T, offerer, answerer *webrtc.PeerConnection) {
	t.Helper()
	if err := answerer.SetRemoteDescription(probeDescription(t, offerer, true)); err != nil {
		t.Fatal(err)
	}
	if err := offerer.SetRemoteDescription(probeDescription(t, answerer, false)); err != nil {
		t.Fatal(err)
	}
}

func TestWebRTCProbeDataChannelAndRTP(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	left, leftNet := probePeer(t, false)
	right, rightNet := probePeer(t, false)
	data := make(chan []byte, 1)
	right.OnDataChannel(func(channel *webrtc.DataChannel) {
		channel.OnMessage(func(message webrtc.DataChannelMessage) { data <- bytes.Clone(message.Data) })
	})
	channel, err := left.CreateDataChannel("probe", nil)
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan struct{})
	channel.OnOpen(func() { close(opened) })
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8}, "probe", "probe")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := left.AddTrack(track)
	if err != nil {
		t.Fatal(err)
	}
	rtcpRead := make(chan struct{})
	go func() {
		defer close(rtcpRead)
		for {
			if _, _, err := sender.ReadRTCP(); err != nil {
				return
			}
		}
	}()
	media := make(chan []byte, 1)
	right.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		packet, _, err := remote.ReadRTP()
		if err == nil {
			media <- bytes.Clone(packet.Payload)
		}
	})
	probeConnect(t, left, right)
	select {
	case <-opened:
	case <-ctx.Done():
		t.Fatal("DataChannel 未打开")
	}
	payload := []byte("public-datachannel-fixture")
	if err := channel.Send(payload); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-data:
		if !bytes.Equal(got, payload) {
			t.Fatal("DataChannel 字节不一致")
		}
	case <-ctx.Done():
		t.Fatal("DataChannel 收包超时")
	}
	// 仅测试 RTP/SRTP 的字节传输，不宣称该虚构负载是可解码的 VP8 视频。
	packet := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: 1, Timestamp: 9000, SSRC: 1}, Payload: []byte{0x10, 0x01, 0x02}}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
mediaLoop:
	for {
		select {
		case <-ticker.C:
			if err := track.WriteRTP(packet); err != nil {
				t.Fatal(err)
			}
			packet.SequenceNumber++
		case got := <-media:
			if !bytes.Equal(got, packet.Payload) {
				t.Fatal("RTP 字节不一致")
			}
			break mediaLoop
		case <-ctx.Done():
			t.Fatal("RTP 收包超时")
		}
	}
	if leftNet.opened.Load() == 0 || rightNet.opened.Load() == 0 {
		t.Fatal("ICE 未使用注入的网络创建 socket")
	}
	_ = left.Close()
	_ = right.Close()
	select {
	case <-rtcpRead:
	case <-time.After(time.Second):
		t.Fatal("关闭后 RTCP 任务未退出")
	}
}

func TestWebRTCProbeNetworkFailureDoesNotBypass(t *testing.T) {
	peer, network := probePeer(t, true)
	if _, err := peer.CreateDataChannel("probe", nil); err != nil {
		t.Fatal(err)
	}
	description := probeDescription(t, peer, true)
	if network.opened.Load() == 0 {
		t.Fatal("未调用网络注入")
	}
	if strings.Contains(description.SDP, "a=candidate:") {
		t.Fatal("网络拒绝创建 socket 后仍生成候选，存在绕过")
	}
}

func TestWebRTCProbeRejectsWrongDTLSFingerprint(t *testing.T) {
	left, _ := probePeer(t, false)
	right, _ := probePeer(t, false)
	channel, err := left.CreateDataChannel("probe", nil)
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan struct{}, 1)
	channel.OnOpen(func() { opened <- struct{}{} })
	if err := right.SetRemoteDescription(probeDescription(t, left, true)); err != nil {
		t.Fatal(err)
	}
	answer := probeDescription(t, right, false)
	lines := strings.Split(answer.SDP, "\r\n")
	changed := false
	for i, line := range lines {
		if strings.HasPrefix(line, "a=fingerprint:sha-256 ") {
			lines[i] = "a=fingerprint:sha-256 " + strings.TrimSuffix(strings.Repeat("00:", 32), ":")
			changed = true
		}
	}
	if !changed {
		t.Fatal("测试 SDP 缺少指纹")
	}
	answer.SDP = strings.Join(lines, "\r\n")
	failed := make(chan struct{}, 1)
	// DTLS 回调在状态写入时同步执行，记录事件而不是关闭之后读取可变终态。
	left.SCTP().Transport().OnStateChange(func(state webrtc.DTLSTransportState) {
		if state == webrtc.DTLSTransportStateFailed {
			select {
			case failed <- struct{}{}:
			default:
			}
		}
	})
	if err := left.SetRemoteDescription(answer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-failed:
	case <-opened:
		t.Fatal("错误 DTLS 指纹仍允许打开 DataChannel")
	case <-time.After(10 * time.Second):
		t.Fatalf("错误 DTLS 指纹未产生失败状态：left=%v/%v/%v right=%v/%v/%v", left.ConnectionState(), left.ICEConnectionState(), left.SCTP().Transport().State(), right.ConnectionState(), right.ICEConnectionState(), right.SCTP().Transport().State())
	}
	select {
	case <-opened:
		t.Fatal("失败后 DataChannel 仍被打开")
	default:
	}
}
