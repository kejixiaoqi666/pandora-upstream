package main

import (
	"encoding/json"
	"io"

	"github.com/aegispanel/nodeagent/certs"
)

// buildInfo 是 --build-info 的输出：版本，以及这份二进制能用的 DNS-01 托管商。
// 发布脚本、CI 和运维用它确认手里的二进制，不必跑起来看日志。
type buildInfo struct {
	Version      string   `json:"version"`
	DNSProviders []string `json:"dns_providers"`
}

func currentBuildInfo() buildInfo {
	return buildInfo{Version: buildVersion, DNSProviders: certs.DNSProviderNames()}
}

// printBuildInfo 把 buildInfo 写成单行 JSON（便于脚本 grep）。
func printBuildInfo(w io.Writer) error {
	return json.NewEncoder(w).Encode(currentBuildInfo())
}
