package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/domainrole"
)

type shopImportService struct {
	Service
	got service.ImportRequest
}

func (s *shopImportService) ImportPage(_ context.Context, req service.ImportRequest) (service.ImportView, error) {
	s.got = req
	return service.ImportView{Link: "https://sub.example.test/abcdef123456/demo-token"}, nil
}
func (*shopImportService) NoteImportView(context.Context, string) {}

func TestShopImportBoundToBrowserAndShop(t *testing.T) {
	sealer, err := crypto.NewSealer(make([]byte, 32), 1)
	if err != nil {
		t.Fatal(err)
	}
	shop := domainrole.Shop{Owner: uuid.New(), Challenge: uuid.New(), Host: "shop.example.test", Sealer: sealer}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	path, err := shop.IssueImport(c, "https://sub.example.test/abcdef123456/demo-token")
	if err != nil {
		t.Fatal(err)
	}
	cookie := w.Result().Cookies()[0]
	if !cookie.Secure || !cookie.HttpOnly || cookie.Domain != "" || cookie.SameSite != http.SameSiteStrictMode || strings.Contains(path, "demo-token") {
		t.Fatal("导入凭证未隔离")
	}
	svc := &shopImportService{}
	h := New(svc, nil, 0)
	if err := h.UseImportPage([]byte(importShellFixture)); err != nil {
		t.Fatal(err)
	}
	e := gin.New()
	e.Use(func(c *gin.Context) { shop.Set(c) })
	h.RegisterRoot(e)
	get := func(withCookie bool, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "https://"+shop.Host+path, nil)
		if withCookie {
			r.AddCookie(cookie)
		}
		out := httptest.NewRecorder()
		e.ServeHTTP(out, r)
		if out.Code != want {
			t.Fatalf("got %d want %d", out.Code, want)
		}
		if want == 200 && (!strings.Contains(out.Body.String(), "https://sub.example.test/") || svc.got.ShopOwner != shop.Owner || svc.got.Token != "demo-token" || svc.got.Prefix != "abcdef123456") {
			t.Fatal("导入页没有使用本店的平台链接")
		}
	}
	get(false, 404)
	get(true, 200)
	shop.Host = "another.example.test"
	get(true, 404)
	shop.Host = "shop.example.test"
	challenge := shop.Challenge
	shop.Challenge = uuid.New()
	get(true, 404)
	shop.Challenge = challenge
	shop.Owner = uuid.New()
	get(true, 404)
}
