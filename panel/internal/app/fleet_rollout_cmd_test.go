package app

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const fleetRolloutJSON = `{"mode":"observe","follow":true,
 "target":{"manifest_sha256":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","version":"v2026.12.2","serial":1797984000,"since":"2026-12-19T04:00:00Z"},
 "pilots":["11111111-1111-4111-8111-111111111111"],"excluded":[{"server_id":"44444444-4444-4444-8444-444444444444","reason":"线路在修"}],
 "updated_at":"2026-12-19T04:00:00Z","state":"rolling","reason":null,"total":5,"on_target":1,"soaked":1,"open":1,"limit":5,
 "machines":[
  {"server_id":"11111111-1111-4111-8111-111111111111","instance_id":"11111111-1111-4111-8111-111111111111","server_name":"tokyo\t01","decision":"send","reason":null,"until":null,"revert":false},
  {"server_id":"22222222-2222-4222-8222-222222222222","instance_id":"22222222-2222-4222-8222-222222222222","server_name":"osaka","decision":"on_target","reason":null,"until":null,"revert":false},
  {"server_id":"33333333-3333-4333-8333-333333333333","instance_id":"33333333-3333-4333-8333-333333333333","server_name":"seoul","decision":"wait","reason":"backoff","until":"2026-12-19T05:15:00+08:00","revert":false},
  {"server_id":"44444444-4444-4444-8444-444444444444","instance_id":"44444444-4444-4444-8444-444444444444","server_name":"taipei","decision":"skip","reason":"excluded","until":null,"revert":false},
  {"server_id":"55555555-5555-4555-8555-555555555555","instance_id":"55555555-5555-4555-8555-555555555555","server_name":"hk","decision":"attention","reason":"signature_invalid","until":null,"revert":false},
  {"server_id":"55555555-5555-4555-8555-555555555555","instance_id":"66666666-6666-4666-8666-666666666666","server_name":"hk","decision":"attention","reason":"no_upgrade_support","until":null,"revert":false},
  {"server_id":"77777777-7777-4777-8777-777777777777","instance_id":"77777777-7777-4777-8777-777777777777","server_name":"sg","decision":"wait","reason":"limit","until":null,"revert":false}
 ]}`

// 摘要行、机器行的列与 --porcelain 的键是面板机上脚本的契约：改了要同步用它的脚本。
func TestFleetRolloutOutput(t *testing.T) {
	sock := serveOnSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/servers/rollout" {
			t.Errorf("请求不对：%s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, fleetRolloutJSON)
	}))

	out, err := runFleet(t, "rollout", "--socket", sock)
	if err != nil {
		t.Fatal(err)
	}
	// 已在目标上的（osaka）不出机器行；到点时刻换成 UTC
	want := "mode\tobserve\tfollow\ttrue\n" +
		"target\tv2026.12.2\t1797984000\t2026-12-19T04:00:00Z\n" +
		"state\trolling\t-\n" +
		"total\t5\ton_target\t1\topen\t1\twaiting\t2\tattention\t1\n" +
		"tokyo 01\tsend\t-\t-\t11111111-1111-4111-8111-111111111111\t11111111-1111-4111-8111-111111111111\n" +
		"seoul\twait\tbackoff\t2026-12-18T21:15:00Z\t33333333-3333-4333-8333-333333333333\t33333333-3333-4333-8333-333333333333\n" +
		"taipei\tskip\texcluded\t-\t44444444-4444-4444-8444-444444444444\t44444444-4444-4444-8444-444444444444\n" +
		"hk\tattention\tsignature_invalid\t-\t55555555-5555-4555-8555-555555555555\t55555555-5555-4555-8555-555555555555\n" +
		"hk\tattention\tno_upgrade_support\t-\t55555555-5555-4555-8555-555555555555\t66666666-6666-4666-8666-666666666666\n" +
		"sg\twait\tlimit\t-\t77777777-7777-4777-8777-777777777777\t77777777-7777-4777-8777-777777777777\n"
	if out != want {
		t.Fatalf("输出不对：\n有 %q\n应 %q", out, want)
	}

	// --porcelain：恰好这些键、这个顺序；ATTENTION 是去重后的服务器 id
	out, err = runFleet(t, "rollout", "--socket", sock, "--porcelain")
	if err != nil {
		t.Fatal(err)
	}
	want = "MODE=observe\nFOLLOW=true\nTARGET_VERSION=v2026.12.2\nTARGET_SERIAL=1797984000\nSTATE=rolling\nREASON=\n" +
		"TOTAL=5\nON_TARGET=1\nOPEN=1\nWAITING=2\nATTENTION=55555555-5555-4555-8555-555555555555\n"
	if out != want {
		t.Fatalf("--porcelain 输出不对：\n有 %q\n应 %q", out, want)
	}

	out, err = runFleet(t, "rollout", "--socket", sock, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	if json.Unmarshal([]byte(out), &a) != nil || json.Unmarshal([]byte(fleetRolloutJSON), &b) != nil || !reflect.DeepEqual(a, b) {
		t.Fatalf("--json 应原样给出响应：%s", out)
	}
}

// 没有目标、带原因的结论：空值在摘要里写 -，在 --porcelain 里留空；原因里的换行不拆行。
func TestFleetRolloutOutputIdle(t *testing.T) {
	sock := serveOnSocket(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"mode":"off","follow":false,"target":null,"pilots":[],"excluded":[],"state":"blocked","reason":"旧的节点轮次\n还在进行",
			"total":0,"on_target":0,"soaked":0,"open":0,"limit":0,"machines":[]}`)
	}))
	out, err := runFleet(t, "rollout", "--socket", sock)
	if want := "mode\toff\tfollow\tfalse\ntarget\t-\t-\t-\nstate\tblocked\t旧的节点轮次 还在进行\ntotal\t0\ton_target\t0\topen\t0\twaiting\t0\tattention\t0\n"; err != nil || out != want {
		t.Fatalf("输出不对：%q %v", out, err)
	}
	out, err = runFleet(t, "rollout", "--socket", sock, "--porcelain")
	if want := "MODE=off\nFOLLOW=false\nTARGET_VERSION=\nTARGET_SERIAL=\nSTATE=blocked\nREASON=旧的节点轮次 还在进行\nTOTAL=0\nON_TARGET=0\nOPEN=0\nWAITING=0\nATTENTION=\n"; err != nil || out != want {
		t.Fatalf("--porcelain 输出不对：%q %v", out, err)
	}
}

func TestFleetRolloutWrites(t *testing.T) {
	type call struct {
		path string
		body map[string]any
	}
	var calls []call
	sock := serveOnSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Errorf("请求体不是 JSON：%v", err)
			}
		}
		calls = append(calls, call{r.Method + " " + r.URL.Path, body})
		switch r.Method {
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case http.MethodPut:
			_, _ = io.WriteString(w, `{"server_id":"11111111-1111-4111-8111-111111111111","reason":"线路在修"}`)
		default:
			_, _ = io.WriteString(w, fleetRolloutJSON)
		}
	}))
	const id = "11111111-1111-4111-8111-111111111111"

	// 只带给出的几项；--follow=false 要带上（不是「没给」）
	out, err := runFleet(t, "rollout", "set", "--socket", sock, "--follow=false", "--target", "current")
	if err != nil || !strings.HasPrefix(out, "mode\tobserve\tfollow\ttrue\n") {
		t.Fatalf("set 应打出改完的现状：%q %v", out, err)
	}
	if c := calls[0]; c.path != "PATCH /v1/servers/rollout" || !reflect.DeepEqual(c.body, map[string]any{"follow": false, "target": "current"}) {
		t.Fatalf("set 请求不对：%+v", c)
	}
	if _, err = runFleet(t, "rollout", "set", "--socket", sock, "--mode", "off", "--pilot", id+",22222222-2222-4222-8222-222222222222"); err != nil {
		t.Fatal(err)
	}
	if c := calls[1]; !reflect.DeepEqual(c.body, map[string]any{"mode": "off", "pilots": []any{id, "22222222-2222-4222-8222-222222222222"}}) {
		t.Fatalf("set 请求不对：%+v", c)
	}
	// --pilot '' 是清空：面板收到空数组，不是没这一项
	if _, err = runFleet(t, "rollout", "set", "--socket", sock, "--pilot", ""); err != nil {
		t.Fatal(err)
	}
	if c := calls[2]; !reflect.DeepEqual(c.body, map[string]any{"pilots": []any{}}) {
		t.Fatalf("清空试点的请求不对：%+v", c)
	}
	// 一项都没给：不发请求
	if _, err = runFleet(t, "rollout", "set", "--socket", sock); err == nil || exitCode(err) != 1 || len(calls) != 3 {
		t.Fatalf("一项都没给应报错、不发请求：%v（%d 次请求）", err, len(calls))
	}

	out, err = runFleet(t, "rollout", "exclude", "--socket", sock, id, "--why", "线路在修")
	if err != nil || out != id+"\t线路在修\n" {
		t.Fatalf("exclude 输出不对：%q %v", out, err)
	}
	if c := calls[3]; c.path != "PUT /v1/servers/rollout/excluded/"+id || !reflect.DeepEqual(c.body, map[string]any{"reason": "线路在修"}) {
		t.Fatalf("exclude 请求不对：%+v", c)
	}
	if _, err = runFleet(t, "rollout", "exclude", "--socket", sock, id); err == nil || len(calls) != 4 {
		t.Fatalf("不写原因应报错、不发请求：%v", err)
	}
	out, err = runFleet(t, "rollout", "include", "--socket", sock, id)
	if err != nil || out != id+"\n" {
		t.Fatalf("include 输出不对：%q %v", out, err)
	}
	if c := calls[4]; c.path != "DELETE /v1/servers/rollout/excluded/"+id || c.body != nil {
		t.Fatalf("include 请求不对：%+v", c)
	}
}
