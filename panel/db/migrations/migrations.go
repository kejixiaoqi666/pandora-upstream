// Package migrations 是新栈的 goose 迁移，SQL 文件嵌入二进制，由 pandora migrate 执行。
//
// 每个迁移都必须有 Down；确实不可逆的在 Down 里写明原因。CI 跑 up → down 到底 → up。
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

// Version 是一个迁移的状态。
type Version struct {
	Version int64
	Name    string
	Applied bool
}

func provider(db *sql.DB) (*goose.Provider, error) {
	return goose.NewProvider(goose.DialectPostgres, db, files)
}

// Up 执行全部未执行的迁移。
func Up(ctx context.Context, db *sql.DB) error {
	p, err := provider(db)
	if err != nil {
		return err
	}
	_, err = p.Up(ctx)
	return err
}

// DownOne 回退一个版本。
func DownOne(ctx context.Context, db *sql.DB) error {
	p, err := provider(db)
	if err != nil {
		return err
	}
	_, err = p.Down(ctx)
	return err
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

// Manifest 返回本二进制内嵌的全部迁移，按版本号升序。部署脚本拿它与面板机上存档的清单逐条比，
// 防止同一个版本号在库里其实是另一份迁移（goose 只记版本号，不记内容）。
func Manifest() ([]ManifestEntry, error) {
	names, err := fs.Glob(files, "*.sql")
	if err != nil {
		return nil, err
	}
	out := make([]ManifestEntry, 0, len(names))
	for _, name := range names {
		v, err := strconv.ParseInt(strings.SplitN(name, "_", 2)[0], 10, 64)
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("迁移文件名没有版本号：%s", name)
		}
		b, err := files.ReadFile(name)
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
	entries, _ := files.ReadDir(".")
	var max int64
	for _, e := range entries {
		n, err := strconv.ParseInt(strings.SplitN(e.Name(), "_", 2)[0], 10, 64)
		if err == nil && n > max {
			max = n
		}
	}
	return max
}
