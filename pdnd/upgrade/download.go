package upgrade

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// downloadTimeout 管一次下载的网络部分。到点没下完不算白下：到手的字节留在 next.part，面板下次再发时接着下。
const downloadTimeout = 5 * time.Minute

// maxETagBytes：比这长的 ETag 不记（续传记录要放得进 MaxSmallFileBytes）。
const maxETagBytes = 256

// partialMeta 是 StateDir/next.part.json：next.part 属于哪个目标、是服务器的哪一种表示。
// 它只用来省流量，不是信任依据：拼出来的文件照样要过清单里的摘要。
type partialMeta struct {
	SHA256   string `json:"sha256"`   // 清单里本机架构的摘要；换了目标就丢弃
	ETag     string `json:"etag"`     // 服务器给的强 ETag，续传时作 If-Range
	Encoding string `json:"encoding"` // next.part 存的表示：空（原文）或 gzip
}

// redactURL 只保留 scheme、host、path，去掉查询串等可能含令牌的部分。
func redactURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	return u.Scheme + "://" + u.Host + path
}

func schemeAllowed(scheme string, allowHTTP bool) bool {
	if scheme == "https" {
		return true
	}
	return allowHTTP && scheme == "http"
}

// plainErr 去掉 *url.Error 的外壳：它的文本里带完整地址（查询串可能有令牌）。
func plainErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err
	}
	return err
}

// strongETag：If-Range 只认强校验值；弱的（W/ 开头）或没有的不能续传。
func strongETag(etag string) bool {
	return len(etag) >= 2 && len(etag) <= maxETagBytes && etag[0] == '"' && etag[len(etag)-1] == '"'
}

// bodyEncoding 读响应的 Content-Encoding；只认原文与 gzip。
func bodyEncoding(h http.Header) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(h.Get("Content-Encoding"))) {
	case "", "identity":
		return "", true
	case "gzip":
		return "gzip", true
	}
	return "", false
}

// parseContentRange 解析 206 的 "bytes <start>-<end>/<total>"。
func parseContentRange(v string) (start, total int64, ok bool) {
	var end int64
	if n, err := fmt.Sscanf(v, "bytes %d-%d/%d", &start, &end, &total); err != nil || n != 3 {
		return 0, 0, false
	}
	return start, total, start >= 0 && start <= end && end == total-1
}

// savedNote 是失败详情的后缀：已经存下多少、下次会接着下。
func savedNote(have, total int64) string {
	switch {
	case have <= 0:
		return ""
	case total > 0:
		return fmt.Sprintf("（已下 %d / %d 字节，下次接着下）", have, total)
	}
	return fmt.Sprintf("（已下 %d 字节，下次接着下）", have)
}

func (a *Agent) removePartial() {
	a.removePartialPair(FilePartial, FilePartialMeta)
	a.removePartialPair(FileV6Partial, FileV6PartialMeta)
}

func (a *Agent) removePartialPair(partName, metaName string) {
	for _, name := range []string{partName, metaName} {
		_ = os.Remove(filepath.Join(a.Dir, name))
	}
}

// loadPartial 返回还能接着下的半截和它的长度：记录完好、属于这个目标、有强 ETag、文件是不超上限的普通文件。
// 其余情况（含上次崩在半路留下的）一律清掉，从头下。
func (a *Agent) loadPartial(wantSHA string, max int64, partName, metaName string) (partialMeta, int64) {
	var m partialMeta
	raw, err := readSmallFile(filepath.Join(a.Dir, metaName))
	if err == nil {
		err = json.Unmarshal(raw, &m)
	}
	fi, statErr := os.Lstat(filepath.Join(a.Dir, partName))
	if err != nil || statErr != nil || m.SHA256 != wantSHA || !strongETag(m.ETag) ||
		(m.Encoding != "" && m.Encoding != "gzip") || !fi.Mode().IsRegular() || fi.Size() == 0 || fi.Size() > max {
		a.removePartialPair(partName, metaName)
		return partialMeta{}, 0
	}
	return m, fi.Size()
}

func (a *Agent) httpClient() *http.Client {
	client := &http.Client{
		Transport: a.Transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("跳转次数超过上限")
			}
			if !schemeAllowed(req.URL.Scheme, a.AllowHTTP) {
				return errors.New("不跟随到非 https 的跳转")
			}
			return nil
		},
	}
	if client.Transport == nil {
		client.Transport = http.DefaultTransport
	}
	return client
}

// download 把 rawURL 的二进制下到 dst 并核对它的摘要是 wantSHA（清单里的值）。
// 网络部分没下完时，到手的字节留在 next.part，下一次调用接着下；下完的那份不管对不对都不留。
func (a *Agent) download(ctx context.Context, rawURL, wantSHA, dst string, max int64) error {
	return a.downloadWithPartial(ctx, rawURL, wantSHA, dst, max, FilePartial, FilePartialMeta)
}

func (a *Agent) downloadV6(ctx context.Context, rawURL, wantSHA, dst string, max int64) error {
	return a.downloadWithPartial(ctx, rawURL, wantSHA, dst, max, FileV6Partial, FileV6PartialMeta)
}

func (a *Agent) downloadWithPartial(ctx context.Context, rawURL, wantSHA, dst string, max int64, partName, metaName string) error {
	if max <= 0 {
		max = MaxBinaryBytes
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		// url.Parse 与 NewRequest 的错误里带完整地址（查询串可能有令牌），不往外带。
		return Errorf(ReasonDownloadFailed, "下载地址无效")
	}

	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()

	encoding, err := a.fetch(ctx, rawURL, redactURL(parsed), wantSHA, max, partName, metaName)
	if err != nil {
		return err
	}
	digest, err := a.unpack(encoding, dst, max, partName)
	// 摘要不符或解不开的那份留着只会让下一次接着错：清掉，下次从头下。
	a.removePartialPair(partName, metaName)
	if err != nil {
		_ = os.Remove(dst)
		return err
	}
	if digest != wantSHA {
		_ = os.Remove(dst)
		return Errorf(ReasonSHA256Mismatch, "下载的二进制摘要与清单不符")
	}
	return nil
}

// fetch 把还缺的字节下进 partName，返回它存的是哪种表示（空或 gzip）。
// partName 存服务器发来的原样字节：面板对节点端回 gzip 表示（约原文的 1/3），按它的偏移续传比按原文省一半以上流量。
func (a *Agent) fetch(ctx context.Context, rawURL, where, wantSHA string, max int64, partName, metaName string) (string, error) {
	meta, have := a.loadPartial(wantSHA, max, partName, metaName)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", Errorf(ReasonDownloadFailed, "构造下载请求失败：%s", where)
	}
	// 自己写 Accept-Encoding，Transport 就不再透明解压：落盘的偏移与服务器那种表示的偏移一致。
	// 续传时服务器换了一种表示回来，If-Range 或下面对编码的核对会让它退回从头下。
	req.Header.Set("Accept-Encoding", "gzip")
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
		req.Header.Set("If-Range", meta.ETag)
	}

	resp, err := a.httpClient().Do(req)
	if err != nil {
		return "", Errorf(ReasonDownloadFailed, "下载失败：%s：还没收到响应：%v%s", where, plainErr(err), savedNote(have, 0))
	}
	defer resp.Body.Close()

	encoding, encodingOK := bodyEncoding(resp.Header)
	total := resp.ContentLength // 整份的长度；-1 = 服务器没说
	flags := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	switch {
	case resp.StatusCode == http.StatusOK:
		// 没有半截，或服务器上的内容换过了（If-Range 对不上，回的是整份）：从头来。
		a.removePartialPair(partName, metaName)
		have = 0
		if !encodingOK {
			return "", Errorf(ReasonDownloadFailed, "下载的响应是不认识的编码")
		}
		if total > max {
			return "", Errorf(ReasonDownloadFailed, "超过上限 %d 字节", max)
		}
		meta = partialMeta{SHA256: wantSHA, ETag: resp.Header.Get("ETag"), Encoding: encoding}
		if strongETag(meta.ETag) {
			// 记录先于数据落盘：只有数据没有记录的半截认不出属于谁，下次直接清掉。
			body, err := json.Marshal(meta)
			if err == nil {
				err = writeFileAtomic(a.Dir, metaName, body, 0o600)
			}
			if err != nil {
				return "", Errorf(ReasonDownloadFailed, "写续传记录失败：%v", err)
			}
		}
	case resp.StatusCode == http.StatusPartialContent && have > 0:
		start, whole, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != have || whole > max || !encodingOK || encoding != meta.Encoding {
			a.removePartialPair(partName, metaName)
			return "", Errorf(ReasonDownloadFailed, "续传的响应接不上已下的部分，已丢弃，下次从头下")
		}
		total, flags = whole, os.O_WRONLY|os.O_APPEND
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && have > 0:
		a.removePartialPair(partName, metaName)
		return "", Errorf(ReasonDownloadFailed, "下载返回 HTTP 416：已下的部分用不上，已丢弃，下次从头下")
	default:
		// 面板重启、限流之类的一时失败：半截留着
		return "", Errorf(ReasonDownloadFailed, "下载返回 HTTP %d%s", resp.StatusCode, savedNote(have, 0))
	}

	f, err := os.OpenFile(filepath.Join(a.Dir, partName), flags, 0o600)
	if err != nil {
		return "", Errorf(ReasonDownloadFailed, "打开暂存文件失败：%v", err)
	}
	n, copyErr := io.Copy(f, io.LimitReader(resp.Body, max-have+1))
	syncErr := f.Sync()
	closeErr := f.Close()
	have += n
	switch {
	case have > max:
		a.removePartialPair(partName, metaName)
		return "", Errorf(ReasonDownloadFailed, "超过上限 %d 字节", max)
	case syncErr != nil || closeErr != nil:
		a.removePartialPair(partName, metaName)
		return "", Errorf(ReasonDownloadFailed, "写暂存文件失败：%v", errors.Join(syncErr, closeErr))
	case copyErr != nil:
		if !strongETag(meta.ETag) {
			a.removePartialPair(partName, metaName)
			have = 0
		}
		return "", Errorf(ReasonDownloadFailed, "下载失败：%s：传到一半：%v%s", where, plainErr(copyErr), savedNote(have, total))
	case total >= 0 && have != total:
		a.removePartialPair(partName, metaName)
		return "", Errorf(ReasonDownloadFailed, "下载的长度与服务器说的不符，已丢弃，下次从头下")
	}
	return meta.Encoding, nil
}

// unpack 把下完的 partName 还原成原文写到 dst，返回原文的 sha256 小写 hex。
func (a *Agent) unpack(encoding, dst string, max int64, partName string) (string, error) {
	src, err := os.Open(filepath.Join(a.Dir, partName))
	if err != nil {
		return "", Errorf(ReasonDownloadFailed, "打开暂存文件失败：%v", err)
	}
	defer src.Close()
	var r io.Reader = src
	if encoding == "gzip" {
		zr, err := gzip.NewReader(src)
		if err != nil {
			return "", Errorf(ReasonDownloadFailed, "下载的内容解压失败：%v", err)
		}
		defer zr.Close()
		r = zr
	}

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", Errorf(ReasonDownloadFailed, "打开暂存文件失败：%v", err)
	}
	h := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(r, max+1))
	syncErr := out.Sync()
	closeErr := out.Close()
	switch {
	case copyErr != nil:
		return "", Errorf(ReasonDownloadFailed, "下载的内容解压失败：%v", copyErr)
	case syncErr != nil || closeErr != nil:
		return "", Errorf(ReasonDownloadFailed, "写暂存文件失败：%v", errors.Join(syncErr, closeErr))
	case written > max:
		return "", Errorf(ReasonDownloadFailed, "超过上限 %d 字节", max)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
