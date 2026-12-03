package web

import (
	"embed"
	"io/fs"
)

// all: 前缀不能省：Rolldown 会产出下划线开头的公共 chunk，默认规则会把它们漏掉，
// 页面就会在运行时才 404。点开头的 .vite/manifest.json 由 frontend-embed 排除。
//
// 仓库里只提交占位 index.html，保证没有 npm 的机器上 go build / go test 照常通过；
// 发布包由 deploy/build-release.sh 先跑 make frontend-embed，占位页进不了发布物。
//
//go:embed all:admin all:customer
var appFS embed.FS

var (
	AdminApp    = mustSub("admin")
	CustomerApp = mustSub("customer")
)

func mustSub(dir string) fs.FS {
	sub, err := fs.Sub(appFS, dir)
	if err != nil {
		panic(err)
	}
	return sub
}
