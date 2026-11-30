package handler

// 节点端二进制的 gzip 分发：经 Cloudflare 到慢线路（如韩国 CN2 约 90 KB/s）时，32 MB 超过节点端 5 分钟
// 下载上限；压缩后约 1/3，老版本节点也能升级。Go 的 http.Transport 默认带 Accept-Encoding: gzip 并透明解压，
// 节点端校验的仍是解压后的摘要；一键安装用的 curl 不带该头，照旧收原文。

import (
	"bytes"
	"compress/gzip"
	"io"
	"strings"
	"sync"

	"golang.org/x/sync/singleflight"
)

// gzipCache 按内容摘要缓存压缩结果（摘要变了就是另一份，不会错配）；每个架构一份，只两三个条目。
var gzipCache sync.Map // sha256 hex → []byte

// gzipFlight 让同一份产物同时只压一次：下载路由不登录，缓存还没建好时（面板刚启动、刚换版本）并发来的请求
// 各压一遍 32 MB 的最高压缩等于放大，后到的等第一个的结果。
var gzipFlight singleflight.Group

func acceptsGzip(h string) bool {
	for _, part := range strings.Split(h, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		return strings.TrimSpace(strings.ReplaceAll(params, " ", "")) != "q=0"
	}
	return false
}

// gzipArtifact 返回产物的 gzip 压缩结果；第一次请求时压缩，之后读缓存。同一摘要并发来时只有一个去读 src 并压缩，
// 其余的等它的结果、不读自己的 src；压缩失败不进缓存，下一次请求重压。
func gzipArtifact(sha string, src io.Reader) ([]byte, error) {
	if v, ok := gzipCache.Load(sha); ok {
		return v.([]byte), nil
	}
	v, err, _ := gzipFlight.Do(sha, func() (any, error) {
		if v, ok := gzipCache.Load(sha); ok {
			return v, nil
		}
		var buf bytes.Buffer
		zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		if err != nil {
			return nil, err
		}
		if _, err := io.Copy(zw, src); err != nil {
			return nil, err
		}
		if err := zw.Close(); err != nil {
			return nil, err
		}
		gzipCache.Store(sha, buf.Bytes())
		return buf.Bytes(), nil
	})
	if err != nil {
		return nil, err
	}
	return v.([]byte), nil
}
