package web

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Release 是两端一起校验过的只读快照。目录由部署方独占写，摘要校验完整性，
// 不代替部署方对发布来源的认证。已发布目录保留不动，旧标签页仍会按 ID 请求分包。
type Release struct {
	ID    string
	Files map[string][]byte
}

var versionID = regexp.MustCompile(`^[a-f0-9]{64}$`)
var assetName = regexp.MustCompile(`^(admin|customer)/assets/([a-zA-Z0-9_-][a-zA-Z0-9_.-]*/)*[a-zA-Z0-9_-][a-zA-Z0-9_.-]*$`)

// Current 每次取入口时读取原子替换的普通文件。只在明确没有指针时退回嵌入。
func Current(dir, pointer string) (string, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return "", errors.New("前端目录必须是规范绝对路径")
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || real != dir {
		return "", errors.New("前端目录不可用或含软链接")
	}
	name := filepath.Join(dir, pointer)
	info, err := os.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 65 {
		return "", errors.New("前端版本指针不是有效普通文件")
	}
	b, err := os.ReadFile(name)
	id := strings.TrimSuffix(string(b), "\n")
	if err != nil || !versionID.MatchString(id) {
		return "", errors.New("前端版本指针无效")
	}
	return id, nil
}

// Load 按 LC_ALL=C sort 的文件名顺序重建 sha256sum 清单。只读两份入口与 assets，
// 清单外的文件不能经 HTTP 访问；不跟随目录或文件软链接。
func Load(dir, id string) (*Release, error) {
	if !versionID.MatchString(id) || !filepath.IsAbs(dir) {
		return nil, fs.ErrInvalid
	}
	base := filepath.Join(dir, "releases", id)
	if real, err := filepath.EvalSymlinks(base); err != nil || real != base {
		return nil, fs.ErrInvalid
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat("SHA256SUMS")
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil, fs.ErrInvalid
	}
	sums, err := root.ReadFile("SHA256SUMS")
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(sums)) != id {
		return nil, errors.New("前端清单与版本号不符")
	}
	r := &Release{ID: id, Files: make(map[string][]byte)}
	var names []string
	var total int64
	for _, domain := range []string{"admin", "customer"} {
		err := fs.WalkDir(root.FS(), domain, func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			if d.Type()&fs.ModeSymlink != 0 {
				return fs.ErrInvalid
			}
			if name != domain+"/index.html" && !strings.HasPrefix(name, domain+"/assets/") {
				return nil
			}
			if name != domain+"/index.html" && !assetName.MatchString(name) {
				return fs.ErrInvalid
			}
			info, err := d.Info()
			if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
				return fs.ErrInvalid
			}
			total += info.Size()
			if total > 64<<20 || len(names) >= 4096 {
				return errors.New("前端包超过大小或文件数限制")
			}
			b, err := root.ReadFile(name)
			if err != nil {
				return err
			}
			r.Files[name] = b
			names = append(names, name)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(names)
	var actual bytes.Buffer
	for _, name := range names {
		fmt.Fprintf(&actual, "%x  %s\n", sha256.Sum256(r.Files[name]), name)
	}
	if !bytes.Equal(sums, actual.Bytes()) {
		return nil, errors.New("前端文件与清单不符")
	}
	return r, nil
}
