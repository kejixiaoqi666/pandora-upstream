package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
)

func (f *fakeSettings) Downloads(ctx context.Context) (service.Downloads, error) {
	return service.Downloads{Apps: []service.DownloadApp{}}, nil
}

func (f *fakeSettings) PublicDownloads(ctx context.Context) (service.Downloads, error) {
	return service.Downloads{Apps: []service.DownloadApp{}}, nil
}

func (f *fakeSettings) SetDownloads(ctx context.Context, apps []service.DownloadApp) error {
	return nil
}

type fakeDownloads struct {
	fakeSettings
	apps   []service.DownloadApp
	public []service.DownloadApp
	set    int
	err    error
}

func (f *fakeDownloads) Downloads(ctx context.Context) (service.Downloads, error) {
	return service.Downloads{Apps: append([]service.DownloadApp{}, f.apps...)}, nil
}

func (f *fakeDownloads) PublicDownloads(ctx context.Context) (service.Downloads, error) {
	return service.Downloads{Apps: append([]service.DownloadApp{}, f.public...)}, nil
}

func (f *fakeDownloads) SetDownloads(ctx context.Context, apps []service.DownloadApp) error {
	f.set++
	if f.err != nil {
		return f.err
	}
	f.apps = apps
	return nil
}

var (
	authHdr = map[string]string{"X-Test-Auth": "1"}
)

func downloadsEngine(fake *fakeDownloads, admin bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	h := New(fake)
	e := gin.New()
	e.Use(httpx.Errors())
	if admin {
		h.RegisterAdmin(e.Group("/v1"), testKit(h))
	} else {
		h.RegisterPublic(e.Group("/v1"), testKit(h))
	}
	return e
}

func TestGetDownloadsRequiresAuthAndReturnsEmptyArray(t *testing.T) {
	e := downloadsEngine(&fakeDownloads{}, true)
	rec := do(e, http.MethodGet, "/v1/settings/downloads", "", nil)
	if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "unauthorized" {
		t.Fatalf("status %d code %s", rec.Code, errCode(t, rec))
	}
	rec = do(e, http.MethodGet, "/v1/settings/downloads", "", authHdr)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"apps":[]}` {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestSetDownloadsWritesAndEchoesList(t *testing.T) {
	fake := &fakeDownloads{}
	e := downloadsEngine(fake, true)
	body := `{"apps":[{"platform":"ios","name":"Shadowrocket","url":"https://apps.example.test/id1"}]}`
	rec := do(e, http.MethodPost, "/v1/settings/downloads", body, authHdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != body {
		t.Fatalf("echo %s want %s", rec.Body.String(), body)
	}
	if len(fake.apps) != 1 || fake.apps[0] != (service.DownloadApp{Platform: "ios", Name: "Shadowrocket", URL: "https://apps.example.test/id1"}) {
		t.Fatalf("got %+v", fake.apps)
	}
	// 空数组 = 清空
	rec = do(e, http.MethodPost, "/v1/settings/downloads", `{"apps":[]}`, authHdr)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"apps":[]}` || len(fake.apps) != 0 {
		t.Fatalf("clear: status %d body %s apps %+v", rec.Code, rec.Body.String(), fake.apps)
	}
}

func TestSetDownloadsRejectsMissingAppsAndUnknownFields(t *testing.T) {
	fake := &fakeDownloads{}
	e := downloadsEngine(fake, true)
	rec := do(e, http.MethodPost, "/v1/settings/downloads", `{}`, authHdr)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("missing apps: status %d body %s", rec.Code, rec.Body.String())
	}
	for _, body := range []string{`{"apps":[],"x":1}`, `{"apps":[{"platform":"ios","name":"a","url":"https://e.test","x":1}]}`} {
		rec = do(e, http.MethodPost, "/v1/settings/downloads", body, authHdr)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("unknown field %s: status %d body %s", body, rec.Code, rec.Body.String())
		}
	}
	if fake.set != 0 {
		t.Fatalf("rejected requests reached the service: %d", fake.set)
	}
}

func TestSetDownloadsPassesValidationErrorFields(t *testing.T) {
	fake := &fakeDownloads{err: errs.Invalid(map[string]string{"apps.0.url": "下载地址要以 https:// 开头"})}
	e := downloadsEngine(fake, true)
	rec := do(e, http.MethodPost, "/v1/settings/downloads", `{"apps":[{"platform":"ios","name":"a","url":"http://e.test"}]}`, authHdr)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestClientDownloadsIsPublicAndUsesFilteredRead(t *testing.T) {
	fake := &fakeDownloads{
		apps:   []service.DownloadApp{{Platform: "ios", Name: "Evil", URL: "javascript:alert(1)"}},
		public: []service.DownloadApp{{Platform: "windows", Name: "Clash Verge", URL: "https://example.test/cv.exe"}},
	}
	e := downloadsEngine(fake, false)
	rec := do(e, http.MethodGet, "/v1/client-downloads", "", nil)
	want := `{"apps":[{"platform":"windows","name":"Clash Verge","url":"https://example.test/cv.exe"}]}`
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("status %d body %s want %s", rec.Code, rec.Body.String(), want)
	}
}

func TestClientDownloadsEmptyIsArray(t *testing.T) {
	e := downloadsEngine(&fakeDownloads{}, false)
	rec := do(e, http.MethodGet, "/v1/client-downloads", "", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"apps":[]}` {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
}
