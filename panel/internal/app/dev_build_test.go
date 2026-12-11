package app

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/metrics"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// 开发工具（/__dev 接口、pandora dev 子命令、DevLogin）只编进 -tags dev 的二进制。这里按发布的构建方式
// （deploy/build-release.sh 的参数：不带构建标签，CGO_ENABLED=0、-trimpath、-ldflags=-s -w）真编一次，断言二进制里
// 既没有它们的字符串，也没有它们的函数名（-s 去掉的是符号表，函数名还在 pclntab 里，按字节搜得到）；
// 再加 -tags dev 编一个作对照，证明这些标记确实认得出来（否则「没找到」什么也说明不了）。要编两次，-short 时跳过。
func TestReleaseBinaryHasNoDevTools(t *testing.T) {
	if testing.Short() {
		t.Skip("要真编两次二进制")
	}
	root, err := filepath.Abs("../..") // panel/
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	build := func(name string, tags ...string) []byte {
		t.Helper()
		out := filepath.Join(dir, name)
		args := append([]string{"build", "-buildvcs=false", "-trimpath", "-ldflags=-s -w"}, tags...)
		cmd := exec.Command("go", append(args, "-o", out, "./cmd/pandora")...)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build %v: %v\n%s", tags, err, b)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	marks := []string{
		// 字符串：路由、种子口令（审计动作 auth.dev_login 不算：后台安全页的动作中文名表里本来就有，嵌了真前端就会误报）
		"/__dev/preflight", "pandora-dev-pass1",
		// 函数名：只在 dev 文件里定义
		"auth/service.(*Service).DevLogin", "auth/handler.DevLogin", "internal/app.devSeed", "internal/app.(*devPreflight).run",
	}
	release := build("release")
	for _, m := range marks {
		if bytes.Contains(release, []byte(m)) {
			t.Errorf("发布构建的二进制里有开发工具的标记 %q", m)
		}
	}
	dev := build("dev", "-tags", "dev")
	for _, m := range marks {
		if !bytes.Contains(dev, []byte(m)) {
			t.Errorf("对照失败：开发构建里找不到 %q，标记写错了", m)
		}
	}
}

// 发布脚本与发版 workflow 不许带构建标签：带了 dev 就把开发工具发出去了。
func TestReleaseScriptsBuildWithoutTags(t *testing.T) {
	tags := regexp.MustCompile(`(^|\s)-tags[ =]|GOFLAGS=['"]?[^'"\s]*-tags`)
	for _, f := range []string{"../../deploy/build-release.sh", "../../../.github/workflows/release.yml"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if loc := tags.FindIndex(b); loc != nil {
			t.Errorf("%s 里出现构建标签：%q（发布构建不许带 -tags）", f, b[loc[0]:min(loc[1]+20, len(b))])
		}
	}
}

// devTestEngines 按给定 env 建两个引擎（不连库），返回两端以 /__dev 开头的路由（方法 + 路径）。
func devTestEngines(t *testing.T, env string) (devRoutes []string) {
	t.Helper()
	cfg := testConfig(t)
	cfg.Env = env
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	t.Cleanup(func() { _ = rdb.Close() })
	r := &runtime{cfg: cfg, log: zap.NewNop(), redis: rdb}
	svc, err := buildServices(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)
	pub, adm, _ := newEngines(r, svc, realtime.NewHub(nil, nil, 100), metrics.NewHTTP(prometheus.NewRegistry()))
	for _, eng := range []*gin.Engine{pub, adm} {
		for _, ri := range eng.Routes() {
			if strings.HasPrefix(ri.Path, "/__dev") {
				devRoutes = append(devRoutes, ri.Method+" "+ri.Path)
			}
		}
	}
	return devRoutes
}
