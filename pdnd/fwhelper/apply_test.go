package fwhelper

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeRunner struct {
	exists     bool
	existsErr  error
	checkErrs  []error // 按调用顺序消耗；用完后 nil
	applyErr   error
	checks     []string
	applies    []string
	existsCall int
	snap       Snapshot
	snapErr    error
	snapCalls  int
}

func (f *fakeRunner) Snapshot(context.Context) (Snapshot, error) {
	f.snapCalls++
	return f.snap, f.snapErr
}

func (f *fakeRunner) Check(_ context.Context, script string) error {
	f.checks = append(f.checks, script)
	if len(f.checkErrs) == 0 {
		return nil
	}
	err := f.checkErrs[0]
	f.checkErrs = f.checkErrs[1:]
	return err
}

func (f *fakeRunner) Apply(_ context.Context, script string) error {
	f.applies = append(f.applies, script)
	if f.applyErr == nil {
		f.exists = !strings.HasSuffix(script, "delete table "+tbl+"\n")
	}
	return f.applyErr
}

func (f *fakeRunner) TableExists(context.Context) (bool, error) {
	f.existsCall++
	return f.exists, f.existsErr
}

type env struct {
	dir string
	h   *Helper
	r   *fakeRunner
	now time.Time
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "rules"), 0o755))
	must(os.MkdirAll(filepath.Join(dir, "state"), 0o700))
	e := &env{dir: dir, r: &fakeRunner{}, now: testNow}
	e.h = &Helper{
		RulesFile:    filepath.Join(dir, "rules", "rules.json"),
		StatusFile:   filepath.Join(dir, "rules", "status.json"),
		ScannersFile: filepath.Join(dir, "rules", "scanners.json"),
		StateDir:     filepath.Join(dir, "state"),
		Runner:       e.r,
		Now:          func() time.Time { return e.now },
		Listening:    func() ([]uint16, error) { return []uint16{22, 80}, nil },
	}
	return e
}

func (e *env) writeRules(t *testing.T, data []byte) {
	t.Helper()
	if err := os.WriteFile(e.h.RulesFile, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (e *env) status(t *testing.T) Status {
	t.Helper()
	data, err := os.ReadFile(e.h.StatusFile)
	if err != nil {
		t.Fatal(err)
	}
	var st Status
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestRunAppliesAndRecords(t *testing.T) {
	e := newEnv(t)
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.r.checks) != 1 || len(e.r.applies) != 1 || e.r.checks[0] != e.r.applies[0] {
		t.Fatalf("应先干跑再应用同一份脚本：%d %d", len(e.r.checks), len(e.r.applies))
	}
	// 服务端口集合是文件里的端口并上本机监听端口
	if !strings.Contains(e.r.applies[0], "served { 22, 80, 443, 8443 }") {
		t.Errorf("服务端口应并上监听端口：\n%s", e.r.applies[0])
	}
	st := e.status(t)
	if !st.OK || !st.Applied || st.Seq != 7 || st.Source != "rules" || st.Served != 4 || st.Never != 1 || st.Deny != 1 || st.Inputs == "" || st.Reset {
		t.Fatalf("状态不对：%+v", st)
	}
	if !st.At.Equal(e.now) {
		t.Errorf("状态时间不对：%v", st.At)
	}
	lg, err := os.ReadFile(filepath.Join(e.h.StateDir, lastGoodName))
	if err != nil || string(lg) != string(mustJSON(t, baseRules())) {
		t.Fatalf("上一份成功规则没存好：%v", err)
	}
	if fi, err := os.Stat(filepath.Join(e.h.StateDir, lastGoodName)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("last-good 应是 0600：%v", fi)
	}
	if fi, err := os.Stat(e.h.StatusFile); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("状态文件应是 0644（节点要读）：%v", fi)
	}
}

func TestRunMalformedKeepsKernelUntouched(t *testing.T) {
	e := newEnv(t)
	e.r.exists = true // 内核里已经有上一份
	e.writeRules(t, []byte(`{"version":1,"enabled":true,"served_ports":[443],"deny":[{"prefix":"0.0.0.0/0","ttl_sec":60}]}`))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatalf("预期内的拒绝不该让单元失败：%v", err)
	}
	if len(e.r.checks) != 0 || len(e.r.applies) != 0 {
		t.Fatal("不合规的文件不该碰 nft")
	}
	st := e.status(t)
	if st.OK || !strings.Contains(st.Error, "不合规") || st.Applied {
		t.Fatalf("状态应记录拒绝：%+v", st)
	}
	if _, err := os.Stat(filepath.Join(e.h.StateDir, lastGoodName)); err == nil {
		t.Error("被拒绝的文件不该成为 last-good")
	}
}

// 状态里的序号、条数、摘要描述内核里现在的规则：被拒绝的尝试不能把它们冲掉，只多一条错误。
func TestRunRejectionKeepsDescriptionOfKernelRules(t *testing.T) {
	e := newEnv(t)
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	good := e.status(t)
	e.now = e.now.Add(time.Minute)
	e.writeRules(t, []byte(`{"version":1,"seq":99,"enabled":true,"served_ports":[0]}`))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := e.status(t)
	if st.OK || st.Error == "" || st.Applied || !st.At.Equal(e.now) {
		t.Fatalf("应记录这次被拒绝：%+v", st)
	}
	if st.Seq != good.Seq || st.Served != good.Served || st.Never != good.Never || st.Deny != good.Deny || st.Inputs != good.Inputs || !st.Enabled {
		t.Fatalf("序号、条数、摘要应保持内核里那份：%+v 对比 %+v", st, good)
	}
}

func TestRunCheckFailureKeepsPrevious(t *testing.T) {
	e := newEnv(t)
	e.r.exists = true
	e.r.checkErrs = []error{errors.New("干跑失败"), errors.New("重建也失败")}
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.r.applies) != 0 {
		t.Fatal("干跑失败不该应用")
	}
	if st := e.status(t); st.OK || !strings.Contains(st.Error, "干跑失败") {
		t.Fatalf("状态：%+v", st)
	}
}

func TestRunConflictingTableIsRebuilt(t *testing.T) {
	e := newEnv(t)
	e.r.exists = true
	e.r.checkErrs = []error{errors.New("File exists")} // 第一次干跑冲突，重建脚本的干跑通过
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.r.applies) != 1 || !strings.HasPrefix(e.r.applies[0], "add table "+tbl+"\ndelete table "+tbl+"\nadd table") {
		t.Fatalf("应改为整体重建：%v", e.r.applies)
	}
	if st := e.status(t); !st.OK || !st.Reset || !st.Applied {
		t.Fatalf("状态应标明重建过：%+v", st)
	}
}

func TestRunApplyFailureIsReported(t *testing.T) {
	e := newEnv(t)
	e.r.exists = true
	e.r.applyErr = errors.New("netlink 拒绝")
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := e.status(t)
	if st.OK || st.Applied || !strings.Contains(st.Error, "原有规则未变") {
		t.Fatalf("状态：%+v", st)
	}
	if _, err := os.Stat(filepath.Join(e.h.StateDir, lastGoodName)); err == nil {
		t.Error("应用失败的规则不该成为 last-good")
	}
}

func TestRunUnchangedDoesNotTouchKernel(t *testing.T) {
	e := newEnv(t)
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.r.checks, e.r.applies = nil, nil
	e.now = e.now.Add(time.Minute)
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.r.checks) != 0 || len(e.r.applies) != 0 {
		t.Fatal("内容与监听端口都没变时不该再动内核")
	}
	if st := e.status(t); !st.OK || st.Applied || !st.At.Equal(e.now) {
		t.Fatalf("应只刷新状态时间：%+v", st)
	}
	// 本机多了一个监听端口：渲染结果变了，要重新应用
	e.h.Listening = func() ([]uint16, error) { return []uint16{22, 80, 9000}, nil }
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.r.applies) != 1 || !strings.Contains(e.r.applies[0], "9000") {
		t.Fatalf("新监听端口应进服务端口集合：%v", e.r.applies)
	}
	// 表被人手工删了：即使内容没变也要重新应用
	e.r.applies = nil
	e.r.exists = false
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.r.applies) != 1 {
		t.Fatal("表不在了应重新应用")
	}
}

func TestRunFallsBackToLastGoodWhenTableMissing(t *testing.T) {
	e := newEnv(t)
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	// 开机：内核里没有表，规则文件被写坏了
	e.r.exists, e.r.applies, e.r.checks = false, nil, nil
	e.writeRules(t, []byte(`{"version":1,"enabled":true,"served_ports":[443,`))
	e.now = e.now.Add(time.Hour)
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.r.applies) != 1 {
		t.Fatalf("表不在时应退回上一份成功的规则：%d", len(e.r.applies))
	}
	st := e.status(t)
	if st.OK || st.Source != "last-good" || !st.Applied || !strings.Contains(st.Error, "已退回上一份") {
		t.Fatalf("状态应写明退回：%+v", st)
	}
}

func TestRunMissingFileLeavesExistingTable(t *testing.T) {
	e := newEnv(t)
	e.r.exists = true
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.r.applies) != 0 {
		t.Fatal("规则文件不在、表在时不该动")
	}
	if st := e.status(t); st.OK || !strings.Contains(st.Error, "不存在") {
		t.Fatalf("状态：%+v", st)
	}
}

func TestRunMissingFileAndNoLastGoodDoesNothing(t *testing.T) {
	e := newEnv(t)
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.r.applies) != 0 {
		t.Fatal("什么规则都没有时不该应用")
	}
	if _, err := os.Stat(e.h.StatusFile); err == nil {
		t.Fatal("节点没启用内核层时助手应安静退出，不写状态文件")
	}
}

func TestRunRefusesWhenListeningPortsUnreadable(t *testing.T) {
	e := newEnv(t)
	e.r.exists = true
	e.h.Listening = func() ([]uint16, error) { return nil, errors.New("读不了 /proc") }
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.r.applies) != 0 {
		t.Fatal("读不到监听端口就不能应用（可能漏掉服务端口）")
	}
	if st := e.status(t); st.OK || !strings.Contains(st.Error, "监听端口") {
		t.Fatalf("状态：%+v", st)
	}
}

func TestRunDisabledRemovesTable(t *testing.T) {
	e := newEnv(t)
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := baseRules()
	r.Enabled = false
	e.writeRules(t, mustJSON(t, r))
	e.r.applies = nil
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.r.applies) != 1 || e.r.applies[0] != "add table "+tbl+"\ndelete table "+tbl+"\n" {
		t.Fatalf("关闭应删表：%v", e.r.applies)
	}
	if st := e.status(t); !st.OK || st.Enabled || !st.Applied {
		t.Fatalf("状态：%+v", st)
	}
}

func TestRunTableQueryFailureIsReported(t *testing.T) {
	e := newEnv(t)
	e.r.existsErr = errors.New("nft 不可用")
	e.writeRules(t, mustJSON(t, baseRules()))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.r.applies) != 0 {
		t.Fatal("查不到表状态就不应用")
	}
	if st := e.status(t); st.OK || !strings.Contains(st.Error, "查询 nft 表") {
		t.Fatalf("状态：%+v", st)
	}
}

func TestRunOversizedFileRejected(t *testing.T) {
	e := newEnv(t)
	e.r.exists = true
	e.writeRules(t, []byte(strings.Repeat(" ", MaxFileBytes+10)))
	if err := e.h.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.r.applies) != 0 {
		t.Fatal("超大文件不该应用")
	}
	if st := e.status(t); st.OK || st.Error == "" {
		t.Fatalf("状态：%+v", st)
	}
}

func TestUnionPorts(t *testing.T) {
	got := unionPorts([]uint16{443, 22, 0}, []uint16{22, 80, 443})
	if len(got) != 3 || got[0] != 22 || got[1] != 80 || got[2] != 443 {
		t.Fatalf("去重、去 0、排序：%v", got)
	}
}
