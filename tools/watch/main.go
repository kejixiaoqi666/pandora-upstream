// watch 是 pandora 生产的外部探测站，跑在 Amp Box 上，用法见 README.md。
//
//	watch monitor  探测、状态页（私有应用）、推 Telegram 与值班线程的 webhook
//	watch hb       心跳接收端（公开应用，令牌鉴权）
package main

import (
	"errors"
	"log"
	"os"
)

func main() {
	log.SetFlags(0)
	var err error
	switch {
	case len(os.Args) == 2 && os.Args[1] == "monitor":
		err = runMonitor()
	case len(os.Args) == 2 && os.Args[1] == "hb":
		err = runHB()
	default:
		err = errors.New("用法：watch monitor | watch hb")
	}
	if err != nil {
		log.Print(err)
		os.Exit(1)
	}
}
