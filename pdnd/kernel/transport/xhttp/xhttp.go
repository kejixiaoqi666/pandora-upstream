package xhttp

import (
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/aegispanel/nodeagent/kernel/base"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Mode is the wire scheduling mode. The values intentionally follow the
// published XHTTP names while the session implementation remains Pandora
// owned.
type Mode string

const (
	Auto       Mode = "auto"
	PacketUp   Mode = "packet-up"
	StreamUp   Mode = "stream-up"
	StreamOne  Mode = "stream-one"
	StreamDown Mode = "stream-down"
)

type Range struct {
	From int
	To   int
}

// Config is a typed, immutable-at-runtime representation of the XHTTP
// surface. It contains no xray protobuf or transport object.
type Config struct {
	Host               string
	Path               string
	Mode               Mode
	Headers            map[string]string
	MaxPost            Range
	MinIntervalMS      Range
	MaxBufferedPosts   int
	StreamUpServerSecs Range

	SessionPlacement     string
	SessionKey           string
	SeqPlacement         string
	SeqKey               string
	UplinkHTTPMethod     string
	UplinkDataPlacement  string
	UplinkDataKey        string
	UplinkChunkSize      Range
	ServerMaxHeaderBytes int
}

func ParseConfig(raw map[string]any) (Config, error) {
	c := Config{
		Mode:               Auto,
		Headers:            make(map[string]string),
		MaxPost:            Range{From: 1_000_000, To: 1_000_000},
		MinIntervalMS:      Range{From: 30, To: 30},
		MaxBufferedPosts:   30,
		StreamUpServerSecs: Range{From: 20, To: 80},
		SessionPlacement:   "path", SessionKey: "session",
		SeqPlacement: "path", SeqKey: "seq",
		UplinkHTTPMethod: "POST", UplinkDataPlacement: "body", UplinkDataKey: "data",
		ServerMaxHeaderBytes: 8192,
	}
	if v := base.RawString(raw, "host"); v != "" {
		c.Host = v
	}
	path, err := normalizeXHTTPPath(base.RawString(raw, "path"))
	if err != nil {
		return Config{}, err
	}
	c.Path = path
	if mode := strings.ToLower(strings.TrimSpace(base.RawString(raw, "mode"))); mode != "" {
		c.Mode = Mode(mode)
	}
	if !validXHTTPMode(c.Mode) {
		return Config{}, fmt.Errorf("xhttp mode %q 不受支持", c.Mode)
	}
	if headers, err := parseXHTTPHeaders(base.RawValue(raw, "headers")); err != nil {
		return Config{}, err
	} else {
		for key, value := range headers {
			c.Headers[key] = value
		}
	}
	if c.MaxPost, err = parseXHTTPRange(base.RawValue(raw, "sc_max_each_post_bytes"), c.MaxPost, 1, 64<<20); err != nil {
		return Config{}, fmt.Errorf("xhttp sc_max_each_post_bytes: %w", err)
	}
	if c.MinIntervalMS, err = parseXHTTPRange(base.RawValue(raw, "sc_min_posts_interval_ms"), c.MinIntervalMS, 0, 24*60*60*1000); err != nil {
		return Config{}, fmt.Errorf("xhttp sc_min_posts_interval_ms: %w", err)
	}
	if c.StreamUpServerSecs, err = parseXHTTPRange(base.RawValue(raw, "sc_stream_up_server_secs"), c.StreamUpServerSecs, 0, 24*60*60); err != nil {
		return Config{}, fmt.Errorf("xhttp sc_stream_up_server_secs: %w", err)
	}
	if v, ok := base.RawInt(base.RawValue(raw, "sc_max_buffered_posts")); ok {
		if v < 0 || v > 10000 {
			return Config{}, fmt.Errorf("xhttp sc_max_buffered_posts 超出范围")
		}
		c.MaxBufferedPosts = v
	}
	for key, dst := range map[string]*string{
		"session_placement": &c.SessionPlacement, "session_key": &c.SessionKey,
		"seq_placement": &c.SeqPlacement, "seq_key": &c.SeqKey,
		"uplink_data_placement": &c.UplinkDataPlacement, "uplink_data_key": &c.UplinkDataKey,
	} {
		if value := base.RawString(raw, key); value != "" {
			*dst = value
		}
	}
	for _, placement := range []struct{ name, value string }{
		{"session_placement", c.SessionPlacement}, {"seq_placement", c.SeqPlacement}, {"uplink_data_placement", c.UplinkDataPlacement},
	} {
		if !validXHTTPPlacement(placement.value, placement.name == "uplink_data_placement") {
			return Config{}, fmt.Errorf("xhttp %s=%q 无效", placement.name, placement.value)
		}
	}
	if method := base.RawString(raw, "uplink_http_method"); method != "" {
		c.UplinkHTTPMethod = strings.ToUpper(method)
	}
	if c.UplinkHTTPMethod != http.MethodPost && c.UplinkHTTPMethod != http.MethodGet {
		return Config{}, fmt.Errorf("xhttp uplink_http_method 仅支持 GET 或 POST")
	}
	if c.UplinkHTTPMethod == http.MethodGet && c.UplinkDataPlacement == "body" {
		// GET 没有请求体：上行数据只能放请求头或 Cookie（Xray 同样拒绝这种组合）。
		return Config{}, fmt.Errorf("xhttp uplink_http_method=GET 需要 uplink_data_placement 为 header 或 cookie")
	}
	if c.UplinkChunkSize, err = parseXHTTPRange(base.RawValue(raw, "uplink_chunk_size"), Range{From: c.MaxPost.From, To: c.MaxPost.To}, 64, 64<<20); err != nil {
		return Config{}, fmt.Errorf("xhttp uplink_chunk_size: %w", err)
	}
	if v, ok := base.RawInt(base.RawValue(raw, "server_max_header_bytes")); ok {
		if v < 1024 || v > 1<<20 {
			return Config{}, fmt.Errorf("xhttp server_max_header_bytes 超出范围")
		}
		c.ServerMaxHeaderBytes = v
	}
	return c, nil
}

func (c Config) RequestPath(sessionID, seq string) (string, error) {
	path := c.Path
	if c.SessionPlacement == "path" {
		if strings.TrimSpace(sessionID) == "" {
			return "", fmt.Errorf("xhttp path session_id 不能为空")
		}
		path = appendXHTTPPath(path, sessionID)
	}
	if c.SeqPlacement == "path" {
		if strings.TrimSpace(seq) == "" {
			return "", fmt.Errorf("xhttp path seq 不能为空")
		}
		path = appendXHTTPPath(path, seq)
	}
	return path, nil
}

func (c Config) ApplyRequestMeta(req *http.Request, sessionID, seq string) error {
	if req == nil || req.URL == nil {
		return fmt.Errorf("xhttp request 不能为空")
	}
	path, err := c.RequestPath(sessionID, seq)
	if err != nil {
		return err
	}
	pathPart, queryPart, _ := strings.Cut(path, "?")
	req.URL.Path = pathPart
	if queryPart != "" {
		req.URL.RawQuery = queryPart
	}
	applyXHTTPMeta(req, c.SessionPlacement, c.SessionKey, sessionID)
	applyXHTTPMeta(req, c.SeqPlacement, c.SeqKey, seq)
	for key, value := range c.Headers {
		req.Header.Set(key, value)
	}
	if c.Host != "" {
		req.Host = c.Host
	}
	return nil
}

func (c Config) ExtractRequestMeta(req *http.Request) (sessionID, seq string, err error) {
	return c.extractRequestMeta(req, false)
}

func (c Config) extractRequestMeta(req *http.Request, allowMissingSeq bool) (sessionID, seq string, err error) {
	return c.extractRequestMetaOptions(req, false, allowMissingSeq)
}

// extractRequestMetaOptions handles packet metadata and stream-one clients.
// Stream-one deliberately uses the base path and carries no path metadata.
// basePath 是配置路径去掉查询串与末尾斜杠。
func (c Config) basePath() string {
	path, _, _ := strings.Cut(c.Path, "?")
	return strings.TrimSuffix(path, "/")
}

// pathMatches 报告请求路径是否落在配置路径之下（等于它或以它加斜杠开头）。
func (c Config) pathMatches(requestPath string) bool {
	path := c.basePath()
	return path == "" || requestPath == path || strings.HasPrefix(requestPath, path+"/")
}

func (c Config) extractRequestMetaOptions(req *http.Request, allowMissingSession, allowMissingSeq bool) (sessionID, seq string, err error) {
	if req == nil || req.URL == nil {
		return "", "", fmt.Errorf("xhttp request 不能为空")
	}
	path := c.basePath()
	requestPath := req.URL.Path
	if !c.pathMatches(requestPath) {
		return "", "", fmt.Errorf("xhttp path 不匹配")
	}
	rest := strings.TrimPrefix(requestPath, path)
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	// Xray's stream-one mode starts on the base path and carries no session or
	// sequence metadata. Accept that one request shape before applying the
	// regular packet/session metadata rules.
	if allowMissingSession && allowMissingSeq && c.SessionPlacement == "path" && (len(parts) == 0 || parts[0] == "") {
		return "", "", nil
	}
	missingSeq := false
	if c.SessionPlacement == "path" {
		if len(parts) == 0 || parts[0] == "" {
			return "", "", fmt.Errorf("xhttp 缺少 session_id")
		}
		sessionID, _ = url.PathUnescape(parts[0])
	}
	if c.SeqPlacement == "path" {
		index := 0
		if c.SessionPlacement == "path" {
			index = 1
		}
		if len(parts) <= index || parts[index] == "" {
			if allowMissingSeq {
				missingSeq = true
			} else {
				return "", "", fmt.Errorf("xhttp 缺少 seq")
			}
		} else {
			seq, _ = url.PathUnescape(parts[index])
		}
	}
	if c.SessionPlacement != "path" {
		sessionID = readXHTTPMeta(req, c.SessionPlacement, c.SessionKey)
	}
	if c.SeqPlacement != "path" {
		seq = readXHTTPMeta(req, c.SeqPlacement, c.SeqKey)
	}
	if sessionID == "" && allowMissingSession {
		// stream-one 不带任何会话元数据（会话放在 query / header / cookie 时同理）。
		return "", "", nil
	}
	if sessionID == "" || (!allowMissingSeq && seq == "") {
		return "", "", fmt.Errorf("xhttp 会话元数据不完整")
	}
	if allowMissingSeq && (missingSeq || seq == "") {
		return sessionID, "", nil
	}
	if _, err := strconv.ParseUint(seq, 10, 64); err != nil {
		return "", "", fmt.Errorf("xhttp seq 无效")
	}
	return sessionID, seq, nil
}

var (
	errXHTTPMethodNotAllowed = errors.New("xhttp method not allowed")
	errXHTTPPayloadTooLarge  = errors.New("xhttp uplink packet too large")
)

// uplinkPayload 按 uplink_data_placement 取 packet-up 上行包的负载（照 Xray 的
// splithttp 服务端）：body 读请求体；header 拼接 {key}-0、{key}-1… 请求头；cookie
// 拼接 {key}_0、{key}_1… Cookie；auto 三者依次拼接。请求头与 Cookie 里是
// base64url（无填充）。超过 sc_max_each_post_bytes 即拒。
func (c Config) uplinkPayload(req *http.Request) ([]byte, error) {
	limit := int64(c.MaxPost.To)
	var out []byte
	placement := c.UplinkDataPlacement
	if placement == "header" || placement == "auto" {
		var encoded strings.Builder
		for i := 0; ; i++ {
			chunk := req.Header.Get(c.UplinkDataKey + "-" + strconv.Itoa(i))
			if chunk == "" {
				break
			}
			encoded.WriteString(chunk)
		}
		decoded, err := base64.RawURLEncoding.DecodeString(encoded.String())
		if err != nil {
			return nil, fmt.Errorf("xhttp uplink header payload: %w", err)
		}
		out = append(out, decoded...)
	}
	if placement == "cookie" || placement == "auto" {
		var encoded strings.Builder
		for i := 0; ; i++ {
			cookie, err := req.Cookie(c.UplinkDataKey + "_" + strconv.Itoa(i))
			if err != nil {
				break
			}
			encoded.WriteString(cookie.Value)
		}
		decoded, err := base64.RawURLEncoding.DecodeString(encoded.String())
		if err != nil {
			return nil, fmt.Errorf("xhttp uplink cookie payload: %w", err)
		}
		out = append(out, decoded...)
	}
	if placement != "header" && placement != "cookie" && req.Body != nil {
		body := io.Reader(req.Body)
		if limit > 0 {
			body = io.LimitReader(req.Body, limit+1)
		}
		data, err := io.ReadAll(body)
		if err != nil {
			return nil, err
		}
		out = append(out, data...)
	}
	if limit > 0 && int64(len(out)) > limit {
		return nil, errXHTTPPayloadTooLarge
	}
	if out == nil {
		out = []byte{}
	}
	return out, nil
}

// classifyRequest 判定一次请求在会话里的角色。
//
//   - stream-one：任何形状都按双工处理（含 Pandora 探针用的「会话/序号」路径）。
//   - packet-up / stream-down：GET 是下行，上行方法须带会话与序号。
//   - auto / stream-up：照 Xray 服务端的逐请求判定。auto 由客户端自己选模式——
//     Xray 在 REALITY 上选 stream-one（配了 downloadSettings 时选 stream-up），
//     其余（TLS h2/h3、明文 h1）选 packet-up；mihomo 同样。所以 auto 必须三种
//     都收：不带会话的上行请求是 stream-one；带会话的 GET 是下行；带会话与序号
//     的上行请求是 packet-up；带会话不带序号的上行请求是 stream-up。stream-up
//     模式不收 packet-up（与 Xray 一致）。
func (c Config) classifyRequest(req *http.Request) (RequestKind, string, string, error) {
	uplinkMethod := req.Method == c.UplinkHTTPMethod
	switch c.Mode {
	case StreamOne:
		if !uplinkMethod {
			return 0, "", "", errXHTTPMethodNotAllowed
		}
		sessionID, seq, err := c.extractRequestMetaOptions(req, true, true)
		return RequestDuplex, sessionID, seq, err
	case PacketUp, StreamDown:
		get := req.Method == http.MethodGet
		if !uplinkMethod && !get {
			return 0, "", "", errXHTTPMethodNotAllowed
		}
		sessionID, seq, err := c.extractRequestMetaOptions(req, false, get)
		// 上行方法配成 GET 时，带序号的 GET 是上行包，不带序号的才是下行（审查 X6）。
		if get && (!uplinkMethod || seq == "") {
			return RequestDownlink, sessionID, seq, err
		}
		return RequestPacket, sessionID, seq, err
	}
	get := req.Method == http.MethodGet
	if !uplinkMethod && !get {
		return 0, "", "", errXHTTPMethodNotAllowed
	}
	sessionID, seq, err := c.extractRequestMetaOptions(req, true, true)
	if err != nil {
		return 0, "", "", err
	}
	if sessionID == "" {
		if !uplinkMethod || seq != "" {
			return 0, "", "", fmt.Errorf("xhttp stream-one 请求不应带序号")
		}
		return RequestDuplex, "", "", nil
	}
	// 上行方法配成 GET 时，带序号的 GET 才是上行包（Xray 同此判定）。
	if get && (seq == "" || !uplinkMethod) {
		return RequestDownlink, sessionID, "", nil
	}
	if seq == "" {
		return RequestStreamUp, sessionID, "", nil
	}
	if c.Mode == StreamUp {
		return 0, "", "", fmt.Errorf("xhttp stream-up 模式不接受 packet-up 上行")
	}
	return RequestPacket, sessionID, seq, nil
}

// UsesSessions 表示这个 mode 下会出现跨请求的会话（需要会话中转）。
// 只有 stream-one 是一请求一连接。
func UsesSessions(mode Mode) bool {
	return mode != StreamOne
}

func validXHTTPMode(mode Mode) bool {
	switch mode {
	case Auto, PacketUp, StreamUp, StreamOne, StreamDown:
		return true
	}
	return false
}

func validXHTTPPlacement(value string, allowBody bool) bool {
	if allowBody && (value == "body" || value == "auto") {
		return true
	}
	switch value {
	case "path", "query", "header", "cookie":
		return true
	}
	return false
}

func normalizeXHTTPPath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		path = "/"
	}
	parts := strings.SplitN(path, "?", 2)
	base := parts[0]
	if base == "" {
		base = "/"
	}
	if !strings.HasPrefix(base, "/") {
		base = "/" + base
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	if strings.ContainsAny(base, "\r\n") {
		return "", fmt.Errorf("xhttp path 包含控制字符")
	}
	if len(parts) == 1 {
		return base, nil
	}
	return base + "?" + parts[1], nil
}

func appendXHTTPPath(path, value string) string {
	base, query, _ := strings.Cut(path, "?")
	base = strings.TrimSuffix(base, "/") + "/" + url.PathEscape(value) + "/"
	if query != "" {
		return base + "?" + query
	}
	return base
}

func applyXHTTPMeta(req *http.Request, placement, key, value string) {
	switch placement {
	case "query":
		q := req.URL.Query()
		q.Set(key, value)
		req.URL.RawQuery = q.Encode()
	case "header":
		req.Header.Set(key, value)
	case "cookie":
		req.AddCookie(&http.Cookie{Name: key, Value: value})
	}
}

func readXHTTPMeta(req *http.Request, placement, key string) string {
	switch placement {
	case "query":
		return req.URL.Query().Get(key)
	case "header":
		return req.Header.Get(key)
	case "cookie":
		if cookie, err := req.Cookie(key); err == nil {
			return cookie.Value
		}
	}
	return ""
}

func parseXHTTPRange(value any, fallback Range, minValue, maxValue int) (Range, error) {
	if value == nil {
		return fallback, nil
	}
	var from, to int
	switch v := value.(type) {
	case map[string]any:
		var ok bool
		from, ok = base.RawInt(v["from"])
		if !ok {
			return Range{}, fmt.Errorf("from 必须是整数")
		}
		to, ok = base.RawInt(v["to"])
		if !ok {
			return Range{}, fmt.Errorf("to 必须是整数")
		}
	default:
		return Range{}, fmt.Errorf("必须是 {from,to}")
	}
	if from < minValue || to < from || to > maxValue {
		return Range{}, fmt.Errorf("范围无效")
	}
	return Range{From: from, To: to}, nil
}

func parseXHTTPHeaders(value any) (map[string]string, error) {
	out := make(map[string]string)
	if value == nil {
		return out, nil
	}
	switch values := value.(type) {
	case map[string]string:
		for key, item := range values {
			out[key] = item
		}
	case map[string]any:
		for key, item := range values {
			text, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("xhttp header %q 必须是字符串", key)
			}
			out[key] = text
		}
	default:
		return nil, fmt.Errorf("xhttp headers 必须是对象")
	}
	for key, value := range out {
		if strings.TrimSpace(key) == "" || strings.ContainsAny(key+value, "\r\n") || http.CanonicalHeaderKey(key) == "" {
			return nil, fmt.Errorf("xhttp header %q 无效", key)
		}
	}
	return out, nil
}
