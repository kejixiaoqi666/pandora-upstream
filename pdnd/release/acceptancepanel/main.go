// Command acceptancepanel 是 runtime-acceptance.sh 的模拟面板（gRPC）。
//
// 实现面板的两个服务：EnrollmentService（一次性令牌 + CSR 换客户端证书）与 ControlService
// （mTLS 会话：Hello → Welcome，按 Hello 报的已应用版本决定发不发配置与名单，收心跳、回执、
// 流量并回 TrafficAck，会话内续期）。观测到的计数写进状态文件，脚本据此判定。
//
// 为什么是 Go：要 gRPC、mTLS 与证书签发，Go 本来就是构建前提，交叉编译一下就能带到没有 Go 的验收机上。
//
// CA 指纹、证书、会话规则按面板契约独立实现，刻意不 import pdnd/panel：夹具借用被测代码的实现，
// 两边一起错时验收照样是绿的。只有 main_test.go 用节点自己的客户端与它对打。
package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// usersVersion 是模拟面板下发的名单版本。
const usersVersion = "u1-acceptance"

// State 是写进状态文件的观测计数。
type State struct {
	Enrolls                 int      `json:"enrolls"`
	EnrollRejections        int      `json:"enroll_rejections"`
	Sessions                int      `json:"sessions"`
	Hellos                  int      `json:"hellos"`
	HellosWithAppliedConfig int      `json:"hellos_with_applied_config"`
	Heartbeats              int      `json:"heartbeats"`
	HeartbeatsWithMetrics   int      `json:"heartbeats_with_metrics"`
	ConfigPhases            []string `json:"config_phases"`
	UsersAcksOK             int      `json:"users_acks_ok"`
	UsersAcksFailed         int      `json:"users_acks_failed"`
	TrafficReports          int      `json:"traffic_reports"`
	OnlineReports           int      `json:"online_reports"`
	Renewals                int      `json:"renewals"`
	BadClientCerts          int      `json:"bad_client_certs"`
	MissingRequestIDs       int      `json:"missing_request_ids"`
	LastRuntime             []string `json:"last_runtime"`
	// HelloBuildSerial 是最近一条 Hello 自报的 build_serial（发布构建 > 0，dev 构建 0）。
	HelloBuildSerial uint64 `json:"hello_build_serial"`
	// UpgradesSent 是发出的 Upgrade 指令数；UpgradeReports 按到达顺序记 "<phase>:<reason_code>"，
	// Hello 里带的 last_upgrade 记成 "HELLO:<phase>:<reason_code>"。
	UpgradesSent   int      `json:"upgrades_sent"`
	UpgradeReports []string `json:"upgrade_reports"`
	// Transports 按 Hello.transport 自报的通道名计 Hello 数（grpc / websocket / https / unspecified）。
	Transports map[string]int `json:"transports"`
}

// upgradeFeature 是在线升级的能力名，按通道契约独立写死（不 import 节点代码）。
const upgradeFeature = "upgrade_v1"

// upgradeJob 是要下发的那一次升级：清单与签名原字节、本机架构的二进制地址。
type upgradeJob struct {
	manifest  []byte
	signature []byte
	url       string
}

type options struct {
	serverName string
	nodePort   int
	statePath  string
	token      string
	// upgrade 非 nil 时，对 Hello 声明了 upgrade_v1 的节点在 Welcome 里回 upgrade_v1 并发一次 Upgrade。
	upgrade *upgradeJob
	// transportOrder 非空时随 Welcome 下发通道优先序（grpc / websocket / https）。
	transportOrder []string
	// nodes 非空时代替缺省的 socks 节点下发（跨机验收用，-nodes-file）；每项的 config 自带 server_port。
	nodes []nodeSpec
	// userUUID 非空时用它当唯一用户（uid 1）的凭据，否则随机。
	userUUID string
}

// nodeSpec 是 -nodes-file 里的一项：节点类型与原样下发的配置文档。
type nodeSpec struct {
	Type   string          `json:"type"`
	Config json.RawMessage `json:"config"`
}

// acceptNode 是下发的一个节点。nodes[0] 也经 nodeID / configJSON / configSHA 访问。
type acceptNode struct {
	id, typ string
	json    []byte
	sha     string
}

type fakePanel struct {
	nodev1.UnimplementedEnrollmentServiceServer
	nodev1.UnimplementedControlServiceServer

	pki        *pki
	creds      credentials.TransportCredentials
	statePath  string
	token      string
	serverID   string
	nodeID     string
	userUUID   string
	configJSON []byte
	configSHA  string
	nodes      []acceptNode
	upgrade    *upgradeJob
	upgradeID  string
	transports []string

	mu sync.Mutex
	// issued 按 request_id 记已签发的证书（同一 request_id 重放返回同一张）；tokenUsedBy 是令牌被哪个 request_id 用了。
	issued      map[string][]byte
	tokenUsedBy string
	state       State
	// upgradeSent：整个进程只发一次 Upgrade，节点升级后重连不再重发（防验收里来回升级）。
	upgradeSent bool
}

func newFakePanel(o options) (*fakePanel, error) {
	if o.nodePort <= 0 || o.nodePort > 65535 {
		return nil, fmt.Errorf("node-port 非法: %d", o.nodePort)
	}
	if strings.TrimSpace(o.token) == "" {
		return nil, errors.New("令牌为空")
	}
	p, err := newPKI()
	if err != nil {
		return nil, err
	}
	cfg, err := p.tlsConfig(o.serverName)
	if err != nil {
		return nil, err
	}
	specs := o.nodes
	if len(specs) == 0 {
		configJSON, err := json.Marshal(map[string]any{"server_port": o.nodePort})
		if err != nil {
			return nil, err
		}
		specs = []nodeSpec{{Type: "socks", Config: configJSON}}
	}
	nodes := make([]acceptNode, 0, len(specs))
	for _, spec := range specs {
		if spec.Type == "" || !json.Valid(spec.Config) {
			return nil, errors.New("节点类型为空或配置不是 JSON")
		}
		sum := sha256.Sum256(spec.Config)
		nodes = append(nodes, acceptNode{id: uuid.NewString(), typ: spec.Type, json: spec.Config, sha: hex.EncodeToString(sum[:])})
	}
	userUUID := o.userUUID
	if userUUID == "" {
		userUUID = uuid.NewString()
	}
	return &fakePanel{
		pki:        p,
		creds:      credentials.NewTLS(cfg),
		statePath:  o.statePath,
		token:      strings.TrimSpace(o.token),
		serverID:   uuid.NewString(),
		nodeID:     nodes[0].id,
		userUUID:   userUUID,
		configJSON: nodes[0].json,
		configSHA:  nodes[0].sha,
		nodes:      nodes,
		upgrade:    o.upgrade,
		upgradeID:  uuid.NewString(),
		transports: o.transportOrder,
		issued:     make(map[string][]byte),
		state:      State{ConfigPhases: []string{}, LastRuntime: []string{}, UpgradeReports: []string{}, Transports: map[string]int{}},
	}, nil
}

// transportPolicy 把 -transport-order 翻成 Welcome.transport_policy；没给就不带。
func (p *fakePanel) transportPolicy() *nodev1.TransportPolicy {
	if len(p.transports) == 0 {
		return nil
	}
	var order []nodev1.Transport
	for _, name := range p.transports {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "grpc":
			order = append(order, nodev1.Transport_TRANSPORT_GRPC)
		case "websocket", "ws":
			order = append(order, nodev1.Transport_TRANSPORT_WEBSOCKET)
		case "https":
			order = append(order, nodev1.Transport_TRANSPORT_HTTPS)
		}
	}
	return &nodev1.TransportPolicy{Order: order}
}

func (p *fakePanel) caFingerprint() string { return p.pki.fingerprint() }

// serve 在 lis 上跑 gRPC，直到 lis 关闭。
func (p *fakePanel) serve(lis net.Listener) error {
	srv := grpc.NewServer(grpc.Creds(p.creds))
	nodev1.RegisterEnrollmentServiceServer(srv, p)
	nodev1.RegisterControlServiceServer(srv, p)
	return srv.Serve(lis)
}

// Enroll：令牌对且没被别的 request_id 用过才签；同一 request_id 重放返回同一张证书。
func (p *fakePanel) Enroll(_ context.Context, req *nodev1.EnrollRequest) (*nodev1.EnrollResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	reject := func(msg string) (*nodev1.EnrollResponse, error) {
		p.state.EnrollRejections++
		p.saveLocked()
		return nil, status.Error(codes.PermissionDenied, msg)
	}
	if subtle.ConstantTimeCompare([]byte(req.GetToken()), []byte(p.token)) != 1 {
		return reject("令牌无效")
	}
	rid := req.GetRequestId()
	if rid == "" {
		return nil, status.Error(codes.InvalidArgument, "request_id 为空")
	}
	if cert, ok := p.issued[rid]; ok {
		return p.enrollResponse(cert), nil
	}
	if p.tokenUsedBy != "" {
		return reject("令牌已用过")
	}
	cert, err := p.pki.signClient(req.GetCsrDer(), p.serverID)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	p.tokenUsedBy = rid
	p.issued[rid] = cert
	p.state.Enrolls++
	p.saveLocked()
	return p.enrollResponse(cert), nil
}

func (p *fakePanel) enrollResponse(cert []byte) *nodev1.EnrollResponse {
	return &nodev1.EnrollResponse{ServerId: p.serverID, CertChainPem: cert, CaBundlePem: p.pki.caPEM}
}

// Session 是控制会话（gRPC）。
func (p *fakePanel) Session(stream grpc.BidiStreamingServer[nodev1.SessionRequest, nodev1.SessionResponse]) error {
	ctx := stream.Context()
	reqID := ""
	if md, _ := metadata.FromIncomingContext(ctx); len(md.Get("x-request-id")) > 0 {
		reqID = md.Get("x-request-id")[0]
	}
	err := p.session(stream, reqID, p.clientCertOK(ctx))
	var se *sessionError
	if errors.As(err, &se) {
		return status.Error(se.grpcCode, se.msg)
	}
	return err
}

// sessionStream 是三种通道共用的收发面：gRPC 服务端流、WebSocket 内层连接、长轮询会话都满足它。
type sessionStream interface {
	Send(*nodev1.SessionResponse) error
	Recv() (*nodev1.SessionRequest, error)
}

// sessionError 是面板主动结束流的原因，各通道译成自己的状态（gRPC status / 帧通道状态帧）。
type sessionError struct {
	grpcCode  codes.Code
	frameCode uint16
	msg       string
}

func (e *sessionError) Error() string { return e.msg }

// 帧通道的状态码（nodeapi/framing 的 Code，这里按契约写死）。
const (
	frameUnauthenticated uint16 = 1
	frameInvalidArgument uint16 = 4
)

// session 跑一条会话：Hello → Welcome → 配置 / 名单 / 升级 → 收上报。clientOK 是鉴权结果（各通道自己算）。
func (p *fakePanel) session(stream sessionStream, reqID string, clientOK bool) error {
	p.record(func(s *State) { s.Sessions++ })
	if !clientOK {
		p.record(func(s *State) { s.BadClientCerts++ })
		return &sessionError{codes.Unauthenticated, frameUnauthenticated, "客户端证书不对"}
	}
	if reqID == "" {
		p.record(func(s *State) { s.MissingRequestIDs++ })
	}
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	hello := first.GetHello()
	if hello == nil {
		return &sessionError{codes.InvalidArgument, frameInvalidArgument, "第一条消息必须是 Hello"}
	}
	transport := strings.ToLower(strings.TrimPrefix(hello.GetTransport().String(), "TRANSPORT_"))
	p.record(func(s *State) {
		s.Hellos++
		s.HelloBuildSerial = hello.GetBuildSerial()
		if s.Transports == nil {
			s.Transports = map[string]int{}
		}
		s.Transports[transport]++
		if lu := hello.GetLastUpgrade(); lu != nil {
			s.UpgradeReports = append(s.UpgradeReports, "HELLO:"+lu.GetPhase().String()+":"+lu.GetReasonCode())
		}
	})
	upgradeNegotiated := p.upgrade != nil && slices.Contains(hello.GetFeatures(), upgradeFeature)
	var features []string
	if upgradeNegotiated {
		features = []string{upgradeFeature}
	}

	var seq uint64
	send := func(r *nodev1.SessionResponse) error {
		seq++
		r.Seq = seq
		return stream.Send(r)
	}
	if err := send(&nodev1.SessionResponse{Body: &nodev1.SessionResponse_Welcome{Welcome: &nodev1.Welcome{
		SessionId: uuid.NewString(), Features: features, PushIntervalSec: 1, HeartbeatIntervalSec: 1, ServerTimeUnixMs: time.Now().UnixMilli(),
		TransportPolicy: p.transportPolicy(),
	}}}); err != nil {
		return err
	}
	if p.helloHasConfig(hello) {
		p.record(func(s *State) { s.HellosWithAppliedConfig++ })
	} else if err := send(&nodev1.SessionResponse{Body: &nodev1.SessionResponse_Config{Config: p.serverConfig()}}); err != nil {
		return err
	}
	for _, n := range p.nodes {
		if p.helloHasUsers(hello, n.id) {
			continue
		}
		if err := send(&nodev1.SessionResponse{Body: &nodev1.SessionResponse_UsersFull{UsersFull: &nodev1.UsersFull{
			NodeId: n.id, Version: usersVersion, ChunkIndex: 0, ChunkTotal: 1,
			Users: []*nodev1.User{{Uid: 1, Uuid: p.userUUID}},
		}}}); err != nil {
			return err
		}
	}
	if upgradeNegotiated && p.takeUpgrade() {
		if err := send(&nodev1.SessionResponse{Body: &nodev1.SessionResponse_Command{Command: &nodev1.Command{
			Kind: &nodev1.Command_Upgrade{Upgrade: &nodev1.Upgrade{
				JobId: p.upgradeID, Manifest: p.upgrade.manifest, Signature: p.upgrade.signature,
				BinaryUrl: p.upgrade.url, ConfirmWithinSec: 60,
			}},
		}}}); err != nil {
			return err
		}
	}

	for {
		req, err := stream.Recv()
		if err != nil {
			return err
		}
		switch body := req.GetBody().(type) {
		case *nodev1.SessionRequest_Heartbeat:
			hb := body.Heartbeat
			p.record(func(s *State) {
				s.Heartbeats++
				if hb.GetMetrics() != nil {
					s.HeartbeatsWithMetrics++
				}
				s.LastRuntime = s.LastRuntime[:0]
				for _, n := range hb.GetNodes() {
					s.LastRuntime = append(s.LastRuntime, n.GetStatus().String())
				}
			})
		case *nodev1.SessionRequest_ConfigAck:
			phase := body.ConfigAck.GetPhase().String()
			p.record(func(s *State) { s.ConfigPhases = append(s.ConfigPhases, phase) })
		case *nodev1.SessionRequest_UsersAck:
			ok := body.UsersAck.GetOk()
			p.record(func(s *State) {
				if ok {
					s.UsersAcksOK++
				} else {
					s.UsersAcksFailed++
				}
			})
		case *nodev1.SessionRequest_Traffic:
			p.record(func(s *State) { s.TrafficReports++ })
			if err := send(&nodev1.SessionResponse{Body: &nodev1.SessionResponse_TrafficAck{
				TrafficAck: &nodev1.TrafficAck{ReportId: body.Traffic.GetReportId()},
			}}); err != nil {
				return err
			}
		case *nodev1.SessionRequest_Online:
			p.record(func(s *State) { s.OnlineReports++ })
		case *nodev1.SessionRequest_UpgradeReport:
			r := body.UpgradeReport
			entry := r.GetPhase().String() + ":" + r.GetReasonCode()
			p.record(func(s *State) { s.UpgradeReports = append(s.UpgradeReports, entry) })
		case *nodev1.SessionRequest_Renew:
			cert, err := p.pki.signClient(body.Renew.GetCsrDer(), p.serverID)
			if err != nil {
				return &sessionError{codes.InvalidArgument, frameInvalidArgument, err.Error()}
			}
			p.record(func(s *State) { s.Renewals++ })
			if err := send(&nodev1.SessionResponse{Body: &nodev1.SessionResponse_Certificate{
				Certificate: &nodev1.Certificate{CertChainPem: cert, CaBundlePem: p.pki.caPEM},
			}}); err != nil {
				return err
			}
		}
	}
}

// takeUpgrade 占下这次进程唯一的一次 Upgrade 下发，并记数。
func (p *fakePanel) takeUpgrade() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.upgradeSent {
		return false
	}
	p.upgradeSent = true
	p.state.UpgradesSent++
	p.saveLocked()
	return true
}

// clientCertOK：gRPC 对端带了本 CA 签的客户端证书（TLS 层已验链），且 URI SAN 是本服务器。
func (p *fakePanel) clientCertOK(ctx context.Context) bool {
	pr, ok := peer.FromContext(ctx)
	if !ok {
		return false
	}
	info, ok := pr.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return false
	}
	return p.certOK(&info.State)
}

// serverConfig 是整份下发（全量，按 nodes 顺序）；ReleaseId 取各节点摘要拼起来的摘要。
func (p *fakePanel) serverConfig() *nodev1.ServerConfig {
	all := sha256.New()
	out := make([]*nodev1.NodeConfig, 0, len(p.nodes))
	for _, n := range p.nodes {
		all.Write([]byte(n.sha))
		out = append(out, &nodev1.NodeConfig{NodeId: n.id, NodeType: n.typ, ConfigJson: n.json, ContentSha256: n.sha})
	}
	return &nodev1.ServerConfig{ReleaseId: hex.EncodeToString(all.Sum(nil))[:16], Nodes: out}
}

// helloHasConfig：每个节点都报了已应用这一版才算。
func (p *fakePanel) helloHasConfig(h *nodev1.Hello) bool {
	for _, n := range p.nodes {
		found := false
		for _, a := range h.GetAppliedConfigs() {
			if a.GetNodeId() == n.id && a.GetContentSha256() == n.sha {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func (p *fakePanel) helloHasUsers(h *nodev1.Hello, nodeID string) bool {
	for _, a := range h.GetAppliedUsers() {
		if a.GetNodeId() == nodeID && a.GetVersion() == usersVersion {
			return true
		}
	}
	return false
}

// record 改状态并立即落盘：脚本随时可能读，也可能在任意时刻杀掉本进程。
func (p *fakePanel) record(change func(*State)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change(&p.state)
	p.saveLocked()
}

// saveLocked 原子写状态文件（写临时文件再 rename）；statePath 为空不写。
func (p *fakePanel) saveLocked() {
	if p.statePath == "" {
		return
	}
	raw, _ := json.Marshal(p.state)
	tmp, err := os.CreateTemp(filepath.Dir(p.statePath), ".state-*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(raw)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp.Name())
		return
	}
	if err := os.Rename(tmp.Name(), p.statePath); err != nil {
		_ = os.Remove(tmp.Name())
	}
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "handoff" {
		runHandoff()
		return
	}
	listen := flag.String("listen", "127.0.0.1:0", "监听地址")
	serverName := flag.String("server-name", "127.0.0.1", "面板证书的主机名或 IP")
	nodePort := flag.Int("node-port", 0, "下发给节点的入站端口（必填）")
	statePath := flag.String("state", "", "状态文件（必填）")
	tokenFile := flag.String("token-file", "", "接入令牌文件（必填）")
	fpOut := flag.String("ca-fingerprint-out", "", "CA 指纹写到这个文件（必填）")
	upManifest := flag.String("upgrade-manifest", "", "要下发的 pdnd-manifest.json（可选，与 -upgrade-sig、-upgrade-url 一起给）")
	upSig := flag.String("upgrade-sig", "", "pdnd-manifest.json.sig")
	upURL := flag.String("upgrade-url", "", "本机架构二进制的下载地址")
	channelListen := flag.String("channel-listen", "", "WebSocket / HTTPS 长轮询通道的监听地址（空即不开）")
	transportOrder := flag.String("transport-order", "", "随 Welcome 下发的通道优先序，逗号分隔（grpc,websocket,https；空即不带）")
	nodesFile := flag.String("nodes-file", "", "要下发的节点（JSON 数组，每项 {type, config}；空即缺省的 socks 节点）")
	userFile := flag.String("user-uuid-file", "", "唯一用户（uid 1）的凭据文件（空即随机）")
	flag.Parse()
	if *statePath == "" || *tokenFile == "" || *fpOut == "" || *nodePort == 0 {
		log.Fatal("-node-port、-state、-token-file、-ca-fingerprint-out 都必填")
	}
	token, err := os.ReadFile(*tokenFile)
	if err != nil {
		log.Fatal(err)
	}
	job, err := loadUpgradeJob(*upManifest, *upSig, *upURL)
	if err != nil {
		log.Fatal(err)
	}
	var order []string
	if *transportOrder != "" {
		order = strings.Split(*transportOrder, ",")
	}
	var nodes []nodeSpec
	if *nodesFile != "" {
		b, err := os.ReadFile(*nodesFile)
		if err != nil {
			log.Fatal(err)
		}
		if err := json.Unmarshal(b, &nodes); err != nil || len(nodes) == 0 {
			log.Fatal("-nodes-file 不是非空的 JSON 数组")
		}
	}
	var userUUID string
	if *userFile != "" {
		b, err := os.ReadFile(*userFile)
		if err != nil {
			log.Fatal(err)
		}
		userUUID = strings.TrimSpace(string(b))
	}
	p, err := newFakePanel(options{serverName: *serverName, nodePort: *nodePort, statePath: *statePath, token: string(token), upgrade: job, transportOrder: order, nodes: nodes, userUUID: userUUID})
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(*fpOut, []byte(p.caFingerprint()+"\n"), 0o600); err != nil {
		log.Fatal(err)
	}
	p.mu.Lock()
	p.saveLocked()
	p.mu.Unlock()
	lis, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("acceptance panel listening on %s", lis.Addr())
	if *channelListen != "" {
		clis, err := net.Listen("tcp", *channelListen)
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("acceptance panel channel (ws/https) listening on %s", clis.Addr())
		go func() { log.Fatal(p.serveChannel(clis, *serverName)) }()
	}
	log.Fatal(p.serve(lis))
}

// loadUpgradeJob 读 -upgrade-* 三个参数：都不给即不下发升级；只给一部分报错。
func loadUpgradeJob(manifestPath, sigPath, url string) (*upgradeJob, error) {
	if manifestPath == "" && sigPath == "" && url == "" {
		return nil, nil
	}
	if manifestPath == "" || sigPath == "" || url == "" {
		return nil, errors.New("-upgrade-manifest、-upgrade-sig、-upgrade-url 要一起给")
	}
	manifest, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, err
	}
	sig, err := os.ReadFile(sigPath)
	if err != nil {
		return nil, err
	}
	return &upgradeJob{manifest: manifest, signature: sig, url: url}, nil
}
