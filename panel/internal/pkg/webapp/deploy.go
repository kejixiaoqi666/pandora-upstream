package webapp

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/aegispanel/aegis/web"
)

// Deploy 由持升级锁的部署方调用。可信 ID 来自签名认领，不从下载目录读取。
func (s *Releases) Deploy(args []string) (string, error) {
	current, err := web.Current(s.Dir, s.pointer())
	if err != nil {
		return "", err
	}
	pointer := filepath.Join(s.Dir, s.pointer())
	var id string
	switch {
	case len(args) == 1 && args[0] == "status":
		if current == "" {
			return "embedded", nil
		}
		_, err = s.load(current)
		return current, err
	case len(args) == 3 && args[0] == "install":
		id = args[2]
		if err := s.stage(args[1], id); err != nil {
			return "", err
		}
	case len(args) == 2 && args[0] == "rollback":
		id = args[1]
		if id == "embedded" {
			if current != "" {
				err = os.Remove(pointer)
			}
			return id, err
		}
	default:
		return "", errors.New("需要 status、install ARCHIVE ID 或 rollback ID|embedded")
	}
	if _, err := s.load(id); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(s.Dir, ".current-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(id + "\n")
	if err == nil {
		err = f.Chmod(0644)
	}
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	return id, os.Rename(f.Name(), pointer)
}

func (s *Releases) stage(archive, id string) error {
	stage, err := os.MkdirTemp(s.Dir, ".stage-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := web.Unpack(stage, archive, id); err != nil {
		return err
	}
	// 目录一旦可见，旧标签页就能按 ID 请求。发布前走与 serve 完全相同的校验。
	if _, err := (&Releases{Dir: stage}).load(id); err != nil {
		return err
	}
	dir := filepath.Join(s.Dir, "releases")
	if err := os.Mkdir(dir, 0755); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if real, err := filepath.EvalSymlinks(dir); err != nil || real != dir {
		return fs.ErrInvalid
	}
	dest := filepath.Join(dir, id)
	if _, err := os.Lstat(dest); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Rename(filepath.Join(stage, "releases", id), dest)
}
