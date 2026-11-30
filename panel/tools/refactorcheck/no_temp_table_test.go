package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// 运行角色没有 TEMPORARY 权限（deploy/configure-app-role.sql 收回，db-roles 部署测试 must_deny 'create a temp table'）。
// 本地集成测试用超级用户跑，建临时表的代码测不出问题，上线才报 permission denied；所以在源码层挡住。
var createTempTable = regexp.MustCompile(`(?i)create\s+(?:(?:global|local)\s+)?temp(?:orary)?\s+table`)

func TestNoTemporaryTablesInRuntimeCode(t *testing.T) {
	root := moduleRoot(t)
	scanned := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "migrations") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++
		if createTempTable.Match(data) {
			rel, _ := filepath.Rel(root, path)
			t.Errorf("%s 里有 CREATE TEMP[ORARY] TABLE：运行角色没有 TEMPORARY 权限，上线会 permission denied；把范围作为 JSON 数组参数放进子查询", filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if scanned == 0 {
		t.Fatalf("found no .go files under %s", root)
	}
}
