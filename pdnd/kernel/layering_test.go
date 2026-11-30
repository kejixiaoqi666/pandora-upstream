package kernel

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// 分层守卫：kernel 是一个包，分层靠这条测试钉住（编译器管不到同包文件之间的引用）。
//
//	底座（其余文件）← 传输 ← 协议
//
// 底座文件不得引用传输、协议里的顶层声明；传输不得引用协议；协议之间互不引用，
// 唯一的例外在 allowedProtocolEdges。检查按顶层声明的名字匹配（函数、类型、变量、常量，
// 不含方法），是近似判定：宁可误报让人看一眼，也不漏过真实依赖。
// 需要改规则或加例外时，改这里并在提交说明里写理由。

var protocolFilePrefixes = []string{
	"anytls", "fless", "fraw", "hysteria2", "tuic", "juicity", "mieru", "naive",
	"shadowsocks", "shadowtls", "trojan", "vless", "vmess", "proxy",
}

var transportFilePrefixes = []string{

	"websocket_netconn", "httpupgrade_netconn", "native_transport_server",
}

// 协议之间允许的依赖：key 引用 value。
var allowedProtocolEdges = map[string]string{
	// ShadowTLS 是「外层握手 + 内层 Shadowsocks」的组合入站，本来就包着 Shadowsocks 适配器。
	"shadowtls": "shadowsocks",
}

// 装配根：把全部协议注册进注册表，天然引用所有协议。
var assemblyFiles = map[string]bool{"adapter_registry.go": true, "http_serve.go": true, "transport_glue.go": true}

func layerOf(file string) (layer, group string) {
	name := strings.TrimSuffix(file, ".go")
	for _, p := range protocolFilePrefixes {
		if strings.HasPrefix(name, p) {
			return "protocol", p
		}
	}
	for _, p := range transportFilePrefixes {
		if strings.HasPrefix(name, p) {
			return "transport", p
		}
	}
	return "base", "base"
}

func TestKernelLayering(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	parsed := map[string]*ast.File{}
	declFile := map[string]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatalf("解析 %s: %v", f, err)
		}
		parsed[f] = af
		for _, d := range af.Decls {
			switch x := d.(type) {
			case *ast.FuncDecl:
				if x.Recv == nil {
					declFile[x.Name.Name] = f
				}
			case *ast.GenDecl:
				for _, s := range x.Specs {
					switch y := s.(type) {
					case *ast.TypeSpec:
						declFile[y.Name.Name] = f
					case *ast.ValueSpec:
						for _, n := range y.Names {
							declFile[n.Name] = f
						}
					}
				}
			}
		}
	}

	violations := map[string]bool{}
	for f, af := range parsed {
		if assemblyFiles[f] {
			continue
		}
		layer, group := layerOf(f)
		ast.Inspect(af, func(n ast.Node) bool {
			// 选择器右侧是字段或方法名，不是顶层声明的引用。
			if sel, ok := n.(*ast.SelectorExpr); ok {
				ast.Inspect(sel.X, func(m ast.Node) bool { return checkIdent(m, f, layer, group, declFile, violations) })
				return false
			}
			return checkIdent(n, f, layer, group, declFile, violations)
		})
	}
	var list []string
	for v := range violations {
		list = append(list, v)
	}
	sort.Strings(list)
	for _, v := range list {
		t.Errorf("分层违规：%s", v)
	}
}

func checkIdent(n ast.Node, file, layer, group string, declFile map[string]string, out map[string]bool) bool {
	id, ok := n.(*ast.Ident)
	if !ok {
		return true
	}
	df, ok := declFile[id.Name]
	if !ok || df == file {
		return true
	}
	dLayer, dGroup := layerOf(df)
	if dGroup == group {
		return true
	}
	bad := false
	switch layer {
	case "base":
		bad = dLayer != "base"
	case "transport":
		bad = dLayer == "protocol"
	case "protocol":
		bad = dLayer == "protocol" && allowedProtocolEdges[group] != dGroup
	}
	if bad {
		out[file+"（"+layer+"）引用了 "+df+"（"+dLayer+"）的 "+id.Name] = true
	}
	return true
}
