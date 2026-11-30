package handler

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestListUsersFilterFieldErrors(t *testing.T) {
	e := newEngine(&fakeSvc{}, true, nil)
	w := do(e, http.MethodGet, "/v1/users?filter="+url.QueryEscape(`{"created_from":"x","group_id":"y"}`), "")
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	fields := errFields(t, w.Body.Bytes())
	if fields["created_from"] == "" || fields["group_id"] == "" {
		t.Fatalf("fields %v", fields)
	}
	// filter 超过 4096 字节在绑定处就拒
	w = do(e, http.MethodGet, "/v1/users?filter="+strings.Repeat("a", 4097), "")
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("超长 filter status %d", w.Code)
	}
}
