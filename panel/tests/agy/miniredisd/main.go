// miniredisd starts an in-memory Redis server at the given host:port for local E2E testing.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/alicebob/miniredis/v2"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:18379", "listen address")
	flag.Parse()

	mr := miniredis.NewMiniRedis()
	if err := mr.StartAddr(*addr); err != nil {
		fmt.Fprintf(os.Stderr, "miniredisd: %v\n", err)
		os.Exit(1)
	}
	defer mr.Close()
	fmt.Printf("miniredisd listening on %s\n", mr.Addr())

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
}
