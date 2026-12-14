package service

import (
	"os"
	"path/filepath"
	"syscall"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// node-round.sh 主动收轮时独占安装目录。锁父目录而非会被换掉的 pdnd-dist，
// 两种建任务请求从读目标到事务提交、下发完成都持共享锁，互相不阻塞。
func (s *Service) lockJobCreation() (func(), error) {
	f, err := os.Open(filepath.Dir(filepath.Clean(s.pdnd.dir)))
	if err != nil {
		return nil, errs.Wrap(errs.Unavailable, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil { //nolint:gosec // 文件描述符不会超出 int
		_ = f.Close()
		return nil, errs.Newf(errs.Unavailable, "节点升级任务暂不可用，请稍后重试")
	}
	return func() { _ = f.Close() }, nil
}
