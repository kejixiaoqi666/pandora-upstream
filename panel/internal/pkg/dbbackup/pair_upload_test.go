package dbbackup

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPairUpload(t *testing.T) {
	archive := filepath.Join(secureTempDir(t), "pandora-postgres-20260801T031700Z.dump.age")
	payload := bytes.Repeat([]byte("encrypted"), 8192)
	sum := []byte(fmt.Sprintf("%x  %s\n", sha256.Sum256(payload), filepath.Base(archive)))
	for name, data := range map[string][]byte{archive: payload, archive + ".sha256": sum} {
		if err := os.WriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		calls   int
		success bool
	}{
		{"separate", 5, true}, {"reuse", 5, true}, {"retry", 6, true}, {"wrong-length", 4, false}, {"rejected", 4, false}, {"checksum-failed", 5, false}, {"mkdir-failed", 1, false}, {"missing-checksum", 5, false},
		{"accepted", 5, false}, {"multi", 5, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				user, pw, _ := r.BasicAuth()
				if user != "test" || pw != "fixture" {
					t.Error("missing basic auth")
				}
				switch r.Method {
				case "MKCOL":
					if n != 1 || r.URL.Path != "/vault" {
						t.Error("unexpected directory")
					}
					if tc.name == "mkdir-failed" {
						w.WriteHeader(403)
						return
					}
					w.WriteHeader(405)
				case "PUT":
					data, err := io.ReadAll(r.Body)
					expected := payload
					if strings.HasSuffix(r.URL.Path, ".sha256") {
						expected = sum
					}
					if err != nil || !bytes.Equal(data, expected) {
						t.Error("wrong upload content")
					}
					if strings.HasSuffix(r.URL.Path, ".sha256") {
						switch tc.name {
						case "accepted":
							w.WriteHeader(202)
							return
						case "multi":
							w.WriteHeader(207)
							return
						}
					}
					if tc.name == "rejected" || tc.name == "retry" && n == 2 || tc.name == "checksum-failed" && strings.HasSuffix(r.URL.Path, ".sha256") {
						w.WriteHeader(503)
						return
					}
					w.WriteHeader(201)
				case "HEAD":
					if r.URL.Path == "/vault/"+filepath.Base(archive)+".sha256" {
						if tc.name == "missing-checksum" {
							w.WriteHeader(404)
							return
						}
						w.Header().Set("Content-Length", fmt.Sprint(len(sum)))
						return
					}
					if r.URL.Path != "/vault/"+filepath.Base(archive) {
						t.Error("wrong verification object")
					}
					size := len(payload)
					if tc.name == "wrong-length" {
						size++
					}
					w.Header().Set("Content-Length", fmt.Sprint(size))
				default:
					t.Error("unexpected request")
				}
			}))
			defer srv.Close()
			srv.Config.SetKeepAlivesEnabled(tc.name != "separate")
			u, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			c := &WebDAVClient{target: Target{Origin: u, BasePath: "/vault", username: "test", password: "fixture"}, http: srv.Client()}
			var log bytes.Buffer
			start := time.Now()
			err = c.uploadPair(t.Context(), archive, archive+".sha256", &log, 0)
			t.Log(tc.name, time.Since(start))
			if (err == nil) != tc.success || int(calls.Load()) != tc.calls {
				t.Fatalf("calls=%d err=%v %s", calls.Load(), err, log.String())
			}
			if tc.name == "reuse" && strings.Count(log.String(), "reused=true") != 4 || tc.name == "separate" && strings.Contains(log.String(), "reused=true") {
				t.Fatal(log.String())
			}
			for _, s := range []string{"fixture", "/vault", u.Host, filepath.Base(archive)} {
				if strings.Contains(log.String(), s) {
					t.Fatal("sensitive log")
				}
			}
		})
	}
}
