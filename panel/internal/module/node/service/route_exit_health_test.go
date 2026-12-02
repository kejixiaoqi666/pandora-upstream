package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/model"
)

// 故障出口：出站与指向它的规则不注入；出站组剔除故障成员，成员全故障的组（含组套组）整组按故障处理。
func TestChainRouteSectionsSkipsDownExits(t *testing.T) {
	gid := uuid.New()
	ob := func(tag, typ, settings string) model.NodeOutbound {
		return model.NodeOutbound{GroupID: &gid, Tag: tag, Type: typ, Settings: settings}
	}
	rt := func(tag string) model.NodeRoute {
		return model.NodeRoute{GroupID: &gid, Matcher: `{"domain":["` + tag + `.example.com"]}`, OutboundTag: tag}
	}
	g := chainRouteGroup{
		outbounds: []model.NodeOutbound{
			ob("us", "shadowsocks", `{}`), ob("hk", "shadowsocks", `{}`),
			ob("mix", outboundGroupType, `{"members":["us","hk"]}`),
			ob("only", outboundGroupType, `{"members":["us"]}`),
			ob("outer", outboundGroupType, `{"members":["only"]}`),
		},
		routes: []model.NodeRoute{rt("us"), rt("hk"), rt("mix"), rt("only"), rt("outer")},
		down:   map[string]bool{"us": true},
	}
	outs, routes, _, err := chainRouteSections(g, "cr-", []chainRouteMember{{code: 1}}, map[string]bool{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"o": outs, "r": routes})
	s := string(b)
	for _, gone := range []string{`"cr-us"`, `"cr-only"`, `"cr-outer"`, "us.example.com", "only.example.com", "outer.example.com"} {
		if strings.Contains(s, gone) {
			t.Fatalf("不该有 %s：%s", gone, s)
		}
	}
	if len(outs) != 2 || len(routes) != 2 || !strings.Contains(s, `"members":["cr-hk"]`) {
		t.Fatalf("应只剩 hk 与剔除了 us 的 mix：%s", s)
	}

	g.down = nil
	outs, routes, _, err = chainRouteSections(g, "cr-", []chainRouteMember{{code: 1}}, map[string]bool{}, nil)
	if err != nil || len(outs) != 5 || len(routes) != 5 {
		t.Fatalf("没有故障时应全部注入：%d %d %v", len(outs), len(routes), err)
	}
}

// 连续 3 次失败判故障、连续 2 次成功恢复；中间穿插的结果把计数清零。
func TestRouteExitHealthStep(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	fail := errors.New(strings.Repeat("坏", 200))
	var h routeExitHealth
	seq := []struct {
		err     error
		flipped bool
		down    bool
	}{
		{fail, false, false}, {fail, false, false}, {nil, false, false}, // 成功一次清零
		{fail, false, false}, {fail, false, false}, {fail, true, true},
		{fail, false, true}, {nil, false, true}, {fail, false, true}, {nil, false, true}, {nil, true, false},
	}
	for i, c := range seq {
		if got := h.step(c.err, now); got != c.flipped || h.Down != c.down {
			t.Fatalf("第 %d 步：flipped=%v down=%v，应为 %v %v", i, got, h.Down, c.flipped, c.down)
		}
	}
	h.step(fail, now)
	if len([]rune(h.Err)) != routeExitErrMaxRune {
		t.Fatalf("错误原因应截短：%d", len([]rune(h.Err)))
	}
}

// 探测只连公网：出口地址写回环时拒绝，不发出连接；加密方式不认识时报错。
func TestProbeShadowsocksGuards(t *testing.T) {
	ctx := context.Background()
	err := probeShadowsocksExit(ctx, model.NodeOutbound{Settings: `{"server":"127.0.0.1","server_port":8388,"method":"chacha20-ietf-poly1305","password":"x"}`})
	if err == nil || !strings.Contains(err.Error(), "非公网") {
		t.Fatalf("回环地址应被拒：%v", err)
	}
	if err := probeShadowsocksExit(ctx, model.NodeOutbound{Settings: `{"server":"a.example.net","server_port":8388,"method":"nope","password":"x"}`}); err == nil {
		t.Fatal("不认识的加密方式应报错")
	}
	if err := probeShadowsocksExit(ctx, model.NodeOutbound{Settings: `{"server":"","server_port":0}`}); err == nil {
		t.Fatal("没填地址应报错")
	}
}
