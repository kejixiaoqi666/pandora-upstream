//go:build !linux

package kernel

import (
	"errors"
	"os"
)

func (*NativeCore) BindDevices(*os.File, map[string]map[int64]int, bool) (func(), error) {
	return nil, errors.New("设备交接仅支持 Linux")
}
