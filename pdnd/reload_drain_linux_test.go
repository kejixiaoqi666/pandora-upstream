package main

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/kernel"
)

func TestDrainOld(t *testing.T) {
	for _, want := range []string{"idle", "cancelled", "control_read", "promotion_write"} {
		t.Run(want, func(t *testing.T) {
			k := kernel.NewNativeCoreWithLogger(nil, nil)
			if err := k.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			defer k.Close()
			old, next := net.Pipe()
			defer old.Close()
			defer next.Close()
			request, client := net.Pipe()
			client.Close()
			c := &channel{Conn: old, in: json.NewDecoder(old), out: json.NewEncoder(old)}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			result := make(chan string, 1)
			go func() { result <- c.drainOld(ctx, nil, k, request) }()
			if want == "promotion_write" {
				next.Close()
			} else {
				dec := json.NewDecoder(next)
				var msg string
				if err := dec.Decode(&msg); err != nil || msg != "promoted" {
					t.Fatalf("交接确认 %q: %v", msg, err)
				}
				switch want {
				case "control_read":
					next.Close()
				case "cancelled":
					cancel()
				case "idle":
					for range 3 {
						var frame drainFrame
						if err := dec.Decode(&frame); err != nil || frame.Done || frame.Outcome != "" {
							t.Fatalf("过早报告排空: %+v %v", frame, err)
						}
					}
				}
			}
			if got := <-result; got != want {
				t.Fatalf("退出原因 %s，期望 %s", got, want)
			}
		})
	}
}
