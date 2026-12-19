package dbbackup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"time"
)

// UploadPair 只替代双文件 hook。不能用于有签名清单、检查点和远端留存的 webdav-upload。
func UploadPair(ctx context.Context, archive, checksum string, log io.Writer) error {
	raw, err := readPrivateFile("/etc/pandora/backup-pair.json", 64<<10)
	if err != nil {
		return errors.New("backup pair: config unavailable")
	}
	var cfg struct {
		Endpoint string `json:"endpoint"`
		BasePath string `json:"base_path"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&cfg) != nil || ensureJSONEOF(dec) != nil || strings.TrimSpace(cfg.BasePath) == "" || cfg.Username == "" || strings.Contains(cfg.Username, ":") || cfg.Password == "" {
		return errors.New("backup pair: invalid config")
	}
	target, err := ParseTarget(ctx, nil, cfg.Endpoint, cfg.BasePath, cfg.Username, cfg.Password, false)
	if err != nil {
		return errors.New("backup pair: invalid target")
	}
	c := NewWebDAVClient(target)
	defer c.http.CloseIdleConnections()
	return c.uploadPair(ctx, archive, checksum, log, 15*time.Second)
}

func (c *WebDAVClient) uploadPair(ctx context.Context, archive, checksum string, log io.Writer, backoff time.Duration) error {
	pair, err := VerifyLocalPair(archive, checksum)
	if err != nil {
		return errors.New("backup pair: local verification failed")
	}
	if !c.pairRequest(ctx, log, "mkdir", 1, "MKCOL", ArtifactRef{}, nil) {
		return errors.New("backup pair: mkdir failed")
	}
	for _, item := range []struct {
		stage, path string
		ref         ArtifactRef
	}{{"archive", archive, pair.Archive}, {"checksum", checksum, pair.Checksum}} {
		f, _, err := openSecureRegular(item.path, item.ref.Bytes, true)
		if err != nil {
			return errors.New("backup pair: local file unavailable")
		}
		defer f.Close()
		for attempt := 1; ; attempt++ {
			body := io.NewSectionReader(f, 0, item.ref.Bytes)
			if c.pairRequest(ctx, log, item.stage, attempt, http.MethodPut, item.ref, body) {
				break
			}
			if attempt == 3 {
				return fmt.Errorf("backup pair: %s failed", item.stage)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff):
			}
		}
	}
	if !c.pairRequest(ctx, log, "verify", 1, http.MethodHead, pair.Archive, nil) {
		return errors.New("backup pair: remote length verification failed")
	}
	if !c.pairRequest(ctx, log, "verify-checksum", 1, http.MethodHead, pair.Checksum, nil) {
		return errors.New("backup pair: remote checksum length verification failed")
	}
	return nil
}

func (c *WebDAVClient) pairRequest(ctx context.Context, log io.Writer, stage string, attempt int, method string, ref ArtifactRef, body io.Reader) bool {
	start := time.Now()
	// 写完回调可能晚于 Do 返回（HTTP/1.1 响应带 Connection: close 时传输层不等写完），
	// 所以判断前要等它；未完成发送时不以首字节时间（可能是 100 Continue）代替。
	var written atomic.Int64
	var reused atomic.Bool
	wrote := make(chan struct{}, 1)
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) { reused.Store(info.Reused) },
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				written.Store(time.Since(start).Nanoseconds())
			}
			select {
			case wrote <- struct{}{}:
			default:
			}
		},
	}
	req, err := c.request(httptrace.WithClientTrace(ctx, trace), method, ref.Name, body)
	if err != nil {
		return false
	}
	if body != nil {
		req.ContentLength = ref.Bytes
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	resp, err := c.http.Do(req)
	status := 0
	if err == nil {
		status = resp.StatusCode
		_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		// 先关响应体：服务器提前回应又不再读请求体时，关闭会中止连接或流，卡住的写入以出错结束、回调照样到。
		resp.Body.Close()
		select {
		case <-wrote:
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	sent := time.Duration(written.Load())
	total := time.Since(start)
	sendMS, waitMS := int64(-1), int64(-1)
	if sent > 0 {
		sendMS, waitMS = sent.Milliseconds(), (total - sent).Milliseconds()
	}
	fmt.Fprintf(log, "backup pair: stage=%s attempt=%d status=%d reused=%t send_ms=%d wait_ms=%d total_ms=%d\n", stage, attempt, status, reused.Load(), sendMS, waitMS, total.Milliseconds())
	if err != nil {
		return false
	}
	if method == "MKCOL" && status == http.StatusMethodNotAllowed {
		return true
	}
	if status != http.StatusOK && status != http.StatusCreated && status != http.StatusNoContent {
		return false
	}
	if method == http.MethodHead {
		return status == http.StatusOK && resp.ContentLength == ref.Bytes
	}
	return body == nil || sent > 0
}
