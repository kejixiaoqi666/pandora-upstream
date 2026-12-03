package safehttp

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCheckDialAddr(t *testing.T) {
	blocked := []string{
		"127.0.0.1:443", "10.1.2.3:443", "172.16.0.1:443", "192.168.1.1:443",
		"169.254.169.254:80", "100.100.100.200:80", "100.64.0.1:443", "0.0.0.0:443",
		"0.1.2.3:443", "224.0.0.1:443", "255.255.255.255:443", "198.18.0.1:443",
		"[::1]:443", "[fc00::1]:443", "[fd00:ec2::254]:80", "[fe80::1]:443", "[::]:443",
		"[::ffff:127.0.0.1]:443", "[64:ff9b::a00:1]:443", "[64:ff9b:1::a00:1]:443", "[2002:a00:1::1]:443", "[2001:0:a00:1::1]:443", "[ff02::1]:443",
		"[::a00:1]:443", "[::7f00:1]:443", "[fec0::1]:443",
		// 带 zone：不去 zone 时前缀与 IsUnspecified 都不命中，[::%lo] 会连到本机
		"[::%lo]:443", "[::1%lo]:443", "[2002:a00:1::%eth0]:443", "[64:ff9b::7f00:1%eth0]:443",
		"[2001:0:a00:1::%eth0]:443", "[::a00:1%eth0]:443", "[fe80::1%eth0]:443",
	}
	for _, a := range blocked {
		if err := CheckDialAddr(a); err == nil {
			t.Errorf("%s 应当被拒绝", a)
		}
	}
	// 带 zone 的公网地址照样放行：去 zone 不是「带 zone 一律拒」
	for _, a := range []string{"203.0.113.10:443", "[2001:db8::1]:443", "8.8.8.8:443", "[2001:4860:4860::8888%eth0]:443"} {
		if err := CheckDialAddr(a); err != nil {
			t.Errorf("%s 不应被拒绝: %v", a, err)
		}
	}
}

func TestClientDoesNotFollowRedirect(t *testing.T) {
	targetHit := false
	mux := http.NewServeMux()
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/target", http.StatusFound)
	})
	mux.HandleFunc("/target", func(w http.ResponseWriter, r *http.Request) {
		targetHit = true
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := Client(true)
	resp, err := client.Get(srv.URL + "/redirect")
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusFound {
		t.Errorf("状态码 = %d, 期望 %d (302)", resp.StatusCode, http.StatusFound)
	}
	if targetHit {
		t.Error("不应跟随跳转到目标路径")
	}
}

func TestClientRefusesLoopbackWhenNotAllowed(t *testing.T) {
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := Client(false)
	resp, err := client.Get(srv.URL)
	if err == nil {
		resp.Body.Close()
		t.Fatal("未允许访问私网时，请求回环地址应当报错")
	}
	if hit {
		t.Fatal("请求不应到达回环服务")
	}
}

func TestReadBodyLimit(t *testing.T) {
	exact := bytes.Repeat([]byte("a"), MaxResponseBytes)
	data, err := ReadBody(bytes.NewReader(exact))
	if err != nil {
		t.Fatalf("读取正好 %d 字节失败: %v", MaxResponseBytes, err)
	}
	if len(data) != MaxResponseBytes {
		t.Errorf("读取长度 = %d, 期望 %d", len(data), MaxResponseBytes)
	}

	over := bytes.Repeat([]byte("b"), MaxResponseBytes+1)
	_, err = ReadBody(bytes.NewReader(over))
	if err == nil {
		t.Fatal("超过 MaxResponseBytes 时应当返回错误")
	}
	if !strings.Contains(err.Error(), "响应超过 256 KiB") {
		t.Errorf("错误信息不符: %v", err)
	}
}

// 被拦下、连不上时，客户端回的错误里都不能出现解析后的 IP：这些错误会经接口回给管理员（测试连通、发送测试）。
func TestClientErrorsDoNotRevealAddr(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	addr := srv.Listener.Addr().String()
	srv.Close() // 关掉后同一端口连不上
	host, _, _ := strings.Cut(addr, ":")
	get := func(c *http.Client, url string) error {
		resp, err := c.Get(url)
		if resp != nil {
			resp.Body.Close()
		}
		return err
	}

	if err := get(Client(false), "http://localhost.test-safehttp.invalid/x"); err == nil {
		t.Fatal("解析不到的域名应当报错")
	}
	for name, c := range map[string]*http.Client{"拦内网": Client(false), "连不上": Client(true)} {
		err := get(c, "http://"+addr+"/x")
		if err == nil {
			t.Fatalf("%s：应当报错", name)
		}
		msg := strings.ReplaceAll(err.Error(), "http://"+addr+"/x", "") // URL 是调用方自己给的，只看后面的原因
		if strings.Contains(msg, host) {
			t.Errorf("%s：错误里带了地址：%v", name, err)
		}
	}
	var be *BlockedError
	if err := get(Client(false), "http://"+addr+"/x"); !errors.As(err, &be) || be.Addr != host {
		t.Fatalf("拦内网时应当能取出 *BlockedError 与地址，得到 %v", err)
	}
}
