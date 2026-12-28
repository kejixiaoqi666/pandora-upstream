//go:build !windows

package v6core

import (
	"reflect"
	"syscall"
)

func configureSysProcAttr(attr *syscall.SysProcAttr) {
	if attr == nil {
		return
	}
	attr.Setpgid = true
	setPdeathsig(attr)
}

func setPdeathsig(attr *syscall.SysProcAttr) {
	if attr == nil {
		return
	}
	// Pdeathsig 仅在 Linux 的 SysProcAttr 上存在；用反射兼容其他 Unix 平台。
	v := reflect.ValueOf(attr).Elem().FieldByName("Pdeathsig")
	if v.IsValid() && v.CanSet() && v.Kind() == reflect.Int {
		v.SetInt(int64(sigTERM))
	}
}

func killProcessTree(pid int) {
	if pid <= 0 {
		return
	}
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}
