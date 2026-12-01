// Package migrations 是新栈的 goose 迁移，SQL 文件嵌入二进制，由 pandora migrate 执行。
//
// 每个迁移都必须有 Down；确实不可逆的在 Down 里写明原因。CI 跑 up → down 到底 → up。
// 执行入口（Up、DownOne）先按账表核库里已执行的迁移是不是这一版的同一批，见 ledger.go。
package migrations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/pressly/goose/v3"
)

//go:embed *.sql
var files embed.FS

// source 是迁移来源：生产是内嵌的 files；账表的测试换成自己造的迁移（ledger_test.go），清单与 goose 跟着一起换。
var source fs.FS = files

// Version 是一个迁移的状态。
type Version struct {
	Version int64
	Name    string
	Applied bool
}

func provider(db *sql.DB) (*goose.Provider, error) {
	return goose.NewProvider(goose.DialectPostgres, db, source)
}

// Status 返回每个迁移是否已执行。
func Status(ctx context.Context, db *sql.DB) ([]Version, error) {
	p, err := provider(db)
	if err != nil {
		return nil, err
	}
	st, err := p.Status(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Version, 0, len(st))
	for _, s := range st {
		out = append(out, Version{
			Version: s.Source.Version,
			Name:    strings.TrimSuffix(filepath.Base(s.Source.Path), ".sql"),
			Applied: s.State == goose.StateApplied,
		})
	}
	return out, nil
}

// ManifestEntry 是迁移清单的一行：版本号、文件名与文件内容的 SHA-256（小写十六进制）。
type ManifestEntry struct {
	Version int64
	File    string
	SHA256  string
}

// Manifest 返回本二进制内嵌的全部迁移，按版本号升序。对账（ledger.go）拿它与账表逐条比，发布包随附一份
// deploy/MIGRATE-MANIFEST（pandora migrate manifest 的输出）。
func Manifest() ([]ManifestEntry, error) {
	names, err := fs.Glob(source, "*.sql")
	if err != nil {
		return nil, err
	}
	out := make([]ManifestEntry, 0, len(names))
	for _, name := range names {
		v, err := strconv.ParseInt(strings.SplitN(name, "_", 2)[0], 10, 64)
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("迁移文件名没有版本号：%s", name)
		}
		b, err := fs.ReadFile(source, name)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(b)
		out = append(out, ManifestEntry{Version: v, File: name, SHA256: hex.EncodeToString(sum[:])})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// MaxVersion 返回本二进制内嵌的最大迁移号，不代表运行库已经执行到这里。
func MaxVersion() int64 {
	entries, _ := fs.ReadDir(source, ".")
	var max int64
	for _, e := range entries {
		n, err := strconv.ParseInt(strings.SplitN(e.Name(), "_", 2)[0], 10, 64)
		if err == nil && n > max {
			max = n
		}
	}
	return max
}
