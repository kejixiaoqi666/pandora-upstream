module github.com/aegispanel/nodeagent

go 1.26.11

require (
	github.com/aegispanel/nodeapi v0.0.0-00010101000000-000000000000
	github.com/anytls/sing-anytls v0.0.13
	github.com/daeuniverse/outbound v0.0.0-20250219135309-c607702d1c85
	github.com/enfein/mieru/v3 v3.38.2
	github.com/go-acme/lego/v5 v5.5.2
	github.com/gofrs/uuid/v5 v5.5.1
	github.com/google/uuid v1.6.0
	github.com/letsencrypt/pebble/v2 v2.10.1
	github.com/refraction-networking/utls v1.8.3-0.20260301010127-aa6edf4b11af
	github.com/sagernet/sing v0.8.14
	github.com/sagernet/sing-quic v0.6.1
	github.com/sagernet/sing-shadowsocks v0.2.9
	github.com/sagernet/sing-shadowsocks2 v0.2.2
	github.com/sagernet/sing-vmess v0.2.8
	github.com/xtls/reality v0.0.0-20260322125925-9234c772ba8f
	github.com/xtls/xray-core v1.260327.0
	go.uber.org/mock v0.6.0
	golang.org/x/net v0.61.0
	google.golang.org/protobuf v1.36.12
)

require (
	github.com/awnumar/fastrand v0.0.0-20210315215012-30ee0990fa2d // indirect
	github.com/awnumar/memcall v0.0.0-20190816154910-db5ea08008a3 // indirect
	github.com/awnumar/memguard v0.19.1 // indirect
	github.com/cenkalti/backoff/v5 v5.0.3 // indirect
	github.com/daeuniverse/quic-go v0.0.0-20250210145620-2083199a7851 // indirect
	github.com/dgryski/go-camellia v0.0.0-20191119043421-69a8a13fb23d // indirect
	github.com/dgryski/go-idea v0.0.0-20170306091226-d2fb45a411fb // indirect
	github.com/dgryski/go-rc2 v0.0.0-20150621095337-8a9021637152 // indirect
	github.com/eknkc/basex v1.0.1 // indirect
	github.com/ghodss/yaml v1.0.1-0.20220118164431-d8423dcdf344 // indirect
	github.com/go-jose/go-jose/v4 v4.1.5 // indirect
	github.com/go-task/slim-sprig/v3 v3.0.0 // indirect
	github.com/google/pprof v0.0.0-20250208200701-d0013a598941 // indirect
	github.com/letsencrypt/challtestsrv v1.4.2 // indirect
	github.com/mzz2017/disk-bloom v1.0.1 // indirect
	github.com/onsi/ginkgo/v2 v2.23.3 // indirect
	github.com/onsi/gomega v1.37.0 // indirect
	github.com/pelletier/go-toml v1.9.5 // indirect
	github.com/rogpeppe/go-internal v1.14.1 // indirect
	github.com/vishvananda/netlink v1.3.1 // indirect
	gitlab.com/yawning/chacha20.git v0.0.0-20230427033715-7877545b1b37 // indirect
	golang.zx2c4.com/wireguard v0.0.0-20250521234502-f333402bd9cb // indirect
	gopkg.in/yaml.v2 v2.4.0 // indirect
	gvisor.dev/gvisor v0.0.0-20260122175437-89a5d21be8f0 // indirect
	software.sslmate.com/src/go-pkcs12 v0.7.3 // indirect
)

require (
	github.com/andybalholm/brotli v1.2.7 // indirect
	github.com/apernet/quic-go v0.59.1-0.20260217092621-db4786c77a22
	github.com/cloudflare/circl v1.6.5
	github.com/google/btree v1.1.3 // indirect
	github.com/gorilla/websocket v1.5.4-0.20240701034025-d67f41855da4
	github.com/juju/ratelimit v1.0.2
	github.com/klauspost/compress v1.20.2 // indirect
	github.com/klauspost/cpuid/v2 v2.4.0 // indirect
	github.com/metacubex/utls v1.8.8
	github.com/miekg/dns v1.1.73
	github.com/pires/go-proxyproto v0.15.0
	github.com/quic-go/qpack v0.6.0
	github.com/sagernet/quic-go v0.59.0-sing-box-mod.4
	github.com/vishvananda/netns v0.0.5 // indirect
	go4.org/netipx v0.0.0-20231129151722-fdeea329fbba // indirect
	golang.org/x/crypto v0.58.0
	golang.org/x/exp v0.0.0-20260410095643-746e56fc9e2f // indirect
	golang.org/x/mod v0.41.0 // indirect
	golang.org/x/sync v0.24.0 // indirect
	golang.org/x/sys v0.49.0
	golang.org/x/text v0.43.0 // indirect
	golang.org/x/time v0.16.0
	golang.org/x/tools v0.51.0 // indirect
	golang.zx2c4.com/wintun v0.0.0-20230126152724-0fa3db229ce2 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260819154853-08b0e4226688 // indirect
	google.golang.org/grpc v1.84.0
	lukechampine.com/blake3 v1.4.1
)

replace github.com/aegispanel/nodeapi => ../nodeapi
