package upgrade

import (
	"errors"
	"io/fs"
	"os"
	"time"
)

// 只有主面板的心跳循环访问缓存。大文件在后台读，文件变动后不沿用上次结论。
type backupCheck struct {
	file    os.FileInfo
	at      time.Time
	sum     string
	pending chan string
}

type Preflight struct {
	Process, Backup, PreviousSHA256 string
	RemainingSec                    uint32
}

// Preflight 只查节点进程看得到的文件，不读 root 工作区，不承诺助手一定允许退回。
func (a *Agent) Preflight() Preflight {
	p := Preflight{Process: "clear", Backup: "invalid"}
	if a.Draining != nil && a.Draining() {
		p.Process = "draining"
	}
	path := a.binPath() + ".prev"
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		p.Backup = "missing"
		return p
	}
	now := a.now()
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0111 == 0 || fi.Size() <= 0 || fi.Size() > a.maxBytes() || fi.ModTime().After(now.Add(revertClockSkew)) {
		return p
	}
	c := &a.previous
	if c.pending != nil {
		select {
		case c.sum = <-c.pending:
			c.pending = nil
		default:
			p.Backup = "checking"
			return p
		}
	}
	changed := c.file == nil || !os.SameFile(c.file, fi) || c.file.Mode() != fi.Mode() || c.file.Size() != fi.Size() || !c.file.ModTime().Equal(fi.ModTime())
	if changed || now.Sub(c.at) >= 5*time.Minute || now.Before(c.at) {
		// 定期复核时文件没变，本拍仍可用上次摘要；文件变动后必须等新的摘要。
		if changed || now.Sub(c.at) >= 6*time.Minute || now.Before(c.at) {
			c.sum = ""
		}
		done := make(chan string, 1)
		*c = backupCheck{file: fi, at: now, pending: done, sum: c.sum}
		go func() {
			sum, err := sha256File(path)
			if err != nil {
				sum = ""
			}
			done <- sum
		}()
		if c.sum == "" {
			p.Backup = "checking"
			return p
		}
	}
	if c.sum == "" || c.sum == a.BinarySHA256 {
		return p
	}
	p.Backup, p.PreviousSHA256 = "present", c.sum
	left := fi.ModTime().Add(RevertWindow).Sub(now)
	p.RemainingSec = uint32(max(0, min(left, RevertWindow)) / time.Second)
	return p
}
