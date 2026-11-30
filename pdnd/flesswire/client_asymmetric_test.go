package flesswire

import (
	"context"
	"net"
	"testing"
)

func TestClientRejectsInconsistentAsymmetricIdentityBeforeDial(t *testing.T) {
	base := fixtureDirectionClaims()
	for _, change := range []func(*AsymmetricClientOptions){
		func(o *AsymmetricClientOptions) { o.Scope = [16]byte{} },
		func(o *AsymmetricClientOptions) { o.UserID = 0 },
		func(o *AsymmetricClientOptions) { o.Password = "other-public-fixture" },
		func(o *AsymmetricClientOptions) { o.Dial = nil },
	} {
		opts := AsymmetricClientOptions{Scope: base.Scope, UserID: base.UserID, Password: "public-direction-fixture", Dial: func(context.Context, byte) (net.Conn, error) {
			t.Error("非法配置发起了网络拨号")
			return nil, net.ErrClosed
		}}
		change(&opts)
		client, err := NewClient(t.Context(), ClientOptions{Password: "public-direction-fixture", Asymmetric: &opts})
		if err == nil {
			_ = client.Close()
			t.Fatal("不一致的方向与内层身份配置被接受")
		}
	}
}
