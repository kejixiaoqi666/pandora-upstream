package handler

// 防御接口 handler 测试的请求与断言辅助（2026-11-12 批 4.5b 随防御接口从 node 迁入，名字沿用 node 的写法）。

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func doPool(e *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}

func poolErrBody(t *testing.T, w *httptest.ResponseRecorder) (string, map[string]string) {
	t.Helper()
	var env struct {
		Error struct {
			Code   string            `json:"code"`
			Fields map[string]string `json:"fields"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("错误信封解析失败: %v %s", err, w.Body)
	}
	return env.Error.Code, env.Error.Fields
}

func poolExpectErr(t *testing.T, w *httptest.ResponseRecorder, code errs.Code, field string) {
	t.Helper()
	if w.Code != errs.New(code).Status() {
		t.Fatalf("状态码 %d，期望 %d：%s", w.Code, errs.New(code).Status(), w.Body)
	}
	got, fields := poolErrBody(t, w)
	if got != string(code) {
		t.Fatalf("错误码 %q，期望 %q", got, code)
	}
	if field != "" && fields[field] == "" {
		t.Fatalf("fields 缺 %s：%v", field, fields)
	}
}

func poolSortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func poolExpectKeys(t *testing.T, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("JSON 键 %v，期望 %v", got, want)
	}
}

// poolJSONKeys 把 v 编成 JSON 再取对象的键（升序）。
func poolJSONKeys(t *testing.T, v any) ([]string, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return poolSortedKeys(m), m
}
