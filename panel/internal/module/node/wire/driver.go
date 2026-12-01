package wire

// 会话驱动：与传输无关的控制流处理。先收 Hello、登记会话（取代同一实例的旧流），登记后复核身份，
// 发送循环在单独 goroutine、接收循环在另一个；Run 在发送结束或 sess.Done() 加宽限后返回。
// 业务都在 service 的会话管理（service/session*.go）；这里只做收发、proto 互转与结束原因。

import (
	"context"
	"errors"
	"math/big"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/node/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/reqid"
)

// SessionEndGrace 是会话结束后再等多久让最后一条（Tombstone / reconnect）发出去；
// 过了就返回、由传输层取消流，卡在 Send 上的发送循环随之解除。
const SessionEndGrace = 2 * time.Second

// HelloTimeout 是建流后等第一条 Hello 的时限：鉴权只在建流时做一次，不能让一条没发 Hello 的流无限期挂着。
const HelloTimeout = 10 * time.Second

// Stream 是一条控制流在传输层上的收发口。Send 与 Recv 各只由一个 goroutine 调用。
type Stream interface {
	Send(*nodev1.SessionResponse) error
	Recv() (*nodev1.SessionRequest, error)
}

// Authorizer 是驱动复核身份要的 service 方法（*service.Service 实现）。
type Authorizer interface {
	AuthorizeInstance(ctx context.Context, serverID uuid.UUID, certSerial *big.Int) (instanceID uuid.UUID, err error)
}

// Driver 跑一条控制流。零值不可用：Svc 给会话管理器，Auth 给登记前后的身份复核。
type Driver struct {
	Svc  *service.Service
	Auth Authorizer
}

// NewDriver 构造驱动；鉴权就是 svc 本身（生产装配）。
func NewDriver(svc *service.Service) *Driver {
	d := &Driver{Svc: svc}
	if svc != nil {
		d.Auth = svc
	}
	return d
}

// Run 处理一条控制流直到结束。ctx 须已带鉴权结果（WithServerID / WithInstanceID / WithCertSerial）与
// req_id（没有就按 metadata 的 x-request-id 补，见 WithStreamLogger）；transport 记进 Hello 供后台显示。
// 返回 nil 表示正常结束（不会发生：流只在出错或会话结束时结束），否则是 *Error。
func (d *Driver) Run(ctx context.Context, stream Stream, transport nodev1.Transport) error {
	serverID, ok := ServerIDFrom(ctx)
	if !ok {
		return Errorf(CodeUnauthenticated, "未认证的节点")
	}
	serial, ok := CertSerialFrom(ctx)
	if !ok {
		return Errorf(CodeUnauthenticated, "未认证的节点")
	}
	log := plog.From(ctx)

	var m *service.Sessions
	if d.Svc != nil {
		m = d.Svc.SessionManager()
	}
	if m == nil {
		log.Error("会话管理器未装配，拒绝建流")
		return Errorf(CodeUnavailable, "面板暂不可用")
	}
	if d.Auth == nil {
		log.Error("身份复核未装配，拒绝建流")
		return Errorf(CodeUnavailable, "面板暂不可用")
	}

	hello, err := recvHello(stream)
	if err != nil {
		return err
	}
	// 鉴权可能是很久之前做的（流建好后迟迟不发 Hello），登记前后各复核一次，副作用都落在复核之后
	instanceID, ok := InstanceIDFrom(ctx)
	if !ok {
		return Errorf(CodeUnauthenticated, "未认证的节点")
	}
	verify := func(ctx context.Context) error {
		_, err := d.Auth.AuthorizeInstance(ctx, serverID, serial)
		return err
	}
	if lu := hello.GetLastUpgrade(); lu != nil {
		if _, ok := UpgradeReportFromProto(lu); !ok {
			// 与流上的升级回报同口径：不合法就丢，但留一条线索，排查「结局去哪了」时有据可查
			log.Warn("Hello 里的升级结局不合法，忽略", zap.Int("job_id_len", len(lu.GetJobId())), zap.String("phase", lu.GetPhase().String()))
		}
	}
	h := HelloFromProto(hello)
	h.Transport = transportName(transport)
	sess, err := m.OpenInstanceVerified(ctx, serverID, instanceID, h, verify)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrSessionRevoked):
			log.Warn("建流复核发现身份已失效，拒绝")
			return Errorf(CodeReenroll, "接入身份已失效，需要在后台生成新令牌重新接入")
		case errors.Is(err, service.ErrSessionShutdown):
			return Errorf(CodeUnavailable, "面板正在停止")
		case errors.Is(err, service.ErrAlignBusy):
			log.Warn("建流对齐超时，请节点稍后重连")
			return Errorf(CodeUnavailable, "面板繁忙，稍后重连")
		}
		log.Error("建立节点会话失败", zap.Error(err))
		return Errorf(CodeUnavailable, "面板暂不可用")
	}
	defer sess.Close(nil)

	sendDone := make(chan error, 1)
	go func() { sendDone <- sendLoop(ctx, stream, sess) }()
	go recvLoop(ctx, stream, sess, serial)

	select {
	case err = <-sendDone:
	case <-sess.Done():
		t := time.NewTimer(SessionEndGrace)
		select {
		case err = <-sendDone:
		case <-t.C:
			err = sessionError(sess.Err())
		}
		t.Stop()
	}
	return err
}

// transportName 把 proto 的通道种类译成会话层记的名字；旧节点不填按 gRPC 看待。
func transportName(t nodev1.Transport) string {
	switch t {
	case nodev1.Transport_TRANSPORT_WEBSOCKET:
		return service.TransportWebSocket
	case nodev1.Transport_TRANSPORT_HTTPS:
		return service.TransportHTTPS
	default:
		return service.TransportGRPC
	}
}

// transportOf 是 transportName 的反向：认不出的名字返回 UNSPECIFIED（下发时跳过）。
func transportOf(name string) nodev1.Transport {
	switch name {
	case service.TransportGRPC:
		return nodev1.Transport_TRANSPORT_GRPC
	case service.TransportWebSocket:
		return nodev1.Transport_TRANSPORT_WEBSOCKET
	case service.TransportHTTPS:
		return nodev1.Transport_TRANSPORT_HTTPS
	default:
		return nodev1.Transport_TRANSPORT_UNSPECIFIED
	}
}

// recvHello 在 HelloTimeout 内收第一条消息，它必须是 Hello。超时时 Run 返回，传输层取消流，阻塞的 Recv 随之返回。
func recvHello(stream Stream) (*nodev1.Hello, error) {
	type recvd struct {
		msg *nodev1.SessionRequest
		err error
	}
	ch := make(chan recvd, 1)
	go func() {
		msg, err := stream.Recv()
		ch <- recvd{msg, err}
	}()
	t := time.NewTimer(HelloTimeout)
	defer t.Stop()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, &Error{Code: CodeCanceled, Msg: "收 Hello 失败", Cause: r.err}
		}
		if h := r.msg.GetHello(); h != nil {
			return h, nil
		}
		return nil, Errorf(CodeInvalidArgument, "流上第一条消息必须是 Hello")
	case <-t.C:
		return nil, Errorf(CodeDeadline, "建流后没有按时发 Hello")
	}
}

// sendLoop 从会话取下一条要发的消息并写入流；只能由一个 goroutine 调用。
func sendLoop(ctx context.Context, stream Stream, sess *service.Session) error {
	var seq uint64
	for {
		out, err := sess.Next(ctx)
		if err != nil {
			return sessionError(err)
		}
		for msg := range OutboundMessages(out) {
			seq++
			msg.Seq = seq
			if err := stream.Send(msg); err != nil {
				sess.Close(service.ErrSessionPeerGone)
				return &Error{Code: CodeCanceled, Msg: "发送失败", Cause: err}
			}
		}
	}
}

// recvLoop 逐条处理节点发来的消息；Recv 出错（节点断开、流结束）时结束会话，唤醒发送循环。
// 会话已在结束时丢掉后续消息，不入账流量与在线。
func recvLoop(ctx context.Context, stream Stream, sess *service.Session, serial *big.Int) {
	log := plog.From(ctx)
	for {
		req, err := stream.Recv()
		if err != nil {
			sess.Close(service.ErrSessionPeerGone)
			return
		}
		if sess.Ending() {
			return
		}
		switch body := req.GetBody().(type) {
		case *nodev1.SessionRequest_Heartbeat:
			sess.HandleHeartbeat(ctx, HeartbeatFromProto(body.Heartbeat))
		case *nodev1.SessionRequest_Traffic:
			r, ok := TrafficFromProto(body.Traffic)
			if !ok {
				// 编号不合法是节点端 bug：记 ERROR、照样回 ack，免得节点无限重发
				log.Error("流量上报编号不合法，丢弃并回 ack", zap.Uint64("seq", req.GetSeq()))
				sess.AckTraffic(body.Traffic.GetReportId())
				continue
			}
			sess.HandleTraffic(ctx, r)
		case *nodev1.SessionRequest_Online:
			sess.HandleOnline(ctx, OnlineFromProto(body.Online))
		case *nodev1.SessionRequest_AccessReport:
			sess.HandleAccess(ctx, body.AccessReport.GetReportId(), AccessFromProto(body.AccessReport))
		case *nodev1.SessionRequest_AuditReport:
			sess.HandleAudit(ctx, body.AuditReport.GetReportId(), AuditFromProto(body.AuditReport))
		case *nodev1.SessionRequest_DefenseReport:
			sess.HandleDefense(ctx, DefenseFromProto(body.DefenseReport))
		case *nodev1.SessionRequest_ConfigAck:
			a, ok := ConfigAckFromProto(body.ConfigAck)
			if !ok {
				log.Warn("配置回执不合法，忽略", zap.Uint64("seq", req.GetSeq()))
				continue
			}
			sess.HandleConfigAck(ctx, a)
		case *nodev1.SessionRequest_UsersAck:
			a, ok := UsersAckFromProto(body.UsersAck)
			if !ok {
				log.Warn("名单回执不合法，忽略", zap.Uint64("seq", req.GetSeq()))
				continue
			}
			sess.HandleUsersAck(a)
		case *nodev1.SessionRequest_Renew:
			sess.HandleRenew(ctx, serial, body.Renew.GetCsrDer())
		case *nodev1.SessionRequest_UpgradeReport:
			r, ok := UpgradeReportFromProto(body.UpgradeReport)
			if !ok {
				log.Warn("升级回报不合法，忽略", zap.Uint64("seq", req.GetSeq()))
				continue
			}
			sess.HandleUpgradeReport(ctx, r)
		case *nodev1.SessionRequest_Hello:
			log.Warn("流中途又收到 Hello，忽略", zap.Uint64("seq", req.GetSeq()))
		default:
			log.Warn("收到无法识别的消息，忽略", zap.Uint64("seq", req.GetSeq()))
		}
	}
}

// WithStreamLogger 保证流的 ctx 带 req_id 与带 req_id 的 logger：传输层已放好就原样返回，
// 没有就用传来的 x-request-id（不合法则新生成）。server_id 只由鉴权一步挂到 logger 上，这里与会话层都不再加。
func WithStreamLogger(ctx context.Context, requestID string) context.Context {
	if reqid.From(ctx) != "" {
		return ctx
	}
	return plog.WithReqID(ctx, plog.From(ctx), reqid.Normalize(requestID))
}

// sessionError 把会话结束的原因译成结束原因。
func sessionError(err error) error {
	switch {
	case errors.Is(err, service.ErrSessionSuperseded):
		return Errorf(CodeSuperseded, "被同一服务器的新流取代")
	case errors.Is(err, service.ErrSessionTombstoned):
		return Errorf(CodeReenroll, "接入身份已失效，需要在后台生成新令牌重新接入")
	case errors.Is(err, service.ErrSessionOverflow):
		return Errorf(CodeOverflow, "发送队列已满，请重连")
	case errors.Is(err, service.ErrSessionShutdown):
		return Errorf(CodeUnavailable, "面板正在停止")
	case errors.Is(err, service.ErrSessionRenegotiate):
		return Errorf(CodeUnavailable, "面板要求重连以重新协商")
	case errors.Is(err, context.DeadlineExceeded):
		return &Error{Code: CodeDeadline, Msg: "会话超时", Cause: err}
	case errors.Is(err, context.Canceled):
		return &Error{Code: CodeCanceled, Msg: "会话已取消", Cause: err}
	default:
		return Errorf(CodeCanceled, "会话已结束")
	}
}
