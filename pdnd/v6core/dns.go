package v6core

import (
	"bufio"
	"net"
	"os"
	"strings"
)

const defaultResolvConfPath = "/etc/resolv.conf"

var fallbackDNS = []string{"1.1.1.1:53", "8.8.8.8:53"}

// discoverDNS 从 resolv.conf 提取最多四个去重的 IPv4 DNS 地址。
func discoverDNS(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	seen := make(map[string]struct{}, 4)
	var out []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(strings.SplitN(scanner.Text(), "#", 2)[0])
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != "nameserver" {
			continue
		}
		ip := net.ParseIP(fields[1])
		if ip == nil || ip.To4() == nil {
			continue
		}
		addr := ip.To4().String() + ":53"
		if _, ok := seen[addr]; ok {
			continue
		}
		seen[addr] = struct{}{}
		out = append(out, addr)
		if len(out) == 4 {
			break
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func hasDNSArg(args []string) bool {
	for _, arg := range args {
		if arg == "--dns" || strings.HasPrefix(arg, "--dns=") {
			return true
		}
	}
	return false
}

// appendDNSArgs 在没有显式 --dns 时注入本机 DNS；读取失败或无 IPv4 时使用安全公共回退。
func appendDNSArgs(args []string, resolvPath string) []string {
	if hasDNSArg(args) {
		return args
	}
	servers, err := discoverDNS(resolvPath)
	if err != nil || len(servers) == 0 {
		servers = append([]string(nil), fallbackDNS...)
	}
	out := append([]string(nil), args...)
	for _, server := range servers {
		out = append(out, "--dns", server)
	}
	return out
}
