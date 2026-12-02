package handler

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func doReq(e *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}

// expectErr 断言错误信封的状态码、错误码与（可选）字段。
func expectErr(t *testing.T, w *httptest.ResponseRecorder, code errs.Code, field string) {
	t.Helper()
	if w.Code != errs.New(code).Status() {
		t.Fatalf("状态码 %d，期望 %d：%s", w.Code, errs.New(code).Status(), w.Body)
	}
	var env struct {
		Error struct {
			Code   string            `json:"code"`
			Fields map[string]string `json:"fields"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("错误信封解析失败: %v %s", err, w.Body)
	}
	if env.Error.Code != string(code) {
		t.Fatalf("错误码 %q，期望 %q", env.Error.Code, code)
	}
	if field != "" && env.Error.Fields[field] == "" {
		t.Fatalf("fields 缺 %s：%v", field, env.Error.Fields)
	}
}
