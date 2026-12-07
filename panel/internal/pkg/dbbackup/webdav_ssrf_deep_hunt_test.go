package dbbackup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
)

func TestWebDAVSSRFBlocksIPv6TransitionAndZonedAddressesDeepHunt(t *testing.T) {
	// 1) IPv6-embedded IPv4 / site-local transition prefixes must be blocked
	// regardless of allowPrivate, matching safehttp / pdnd publicdial policy.
	transitionAddrs := []struct {
		name string
		ip   string
	}{
		{"6to4 loopback", "2002:7f00:0001::1"},
		{"6to4 metadata", "2002:a9fe:a9fe::1"},
		{"6to4 private", "2002:0a00:0001::1"},
		{"teredo", "2001::1"},
		{"ipv4-compatible loopback", "::7f00:1"},
		{"ipv4-compatible metadata", "::a9fe:a9fe"},
		{"deprecated site-local", "fec0::1"},
	}
	for _, tc := range transitionAddrs {
		addr := netip.MustParseAddr(tc.ip)
		for _, allowPrivate := range []bool{false, true} {
			if allowedAddress(addr, allowPrivate) {
				t.Errorf("allowedAddress(%s [%s], allowPrivate=%t) = true, want false", tc.name, tc.ip, allowPrivate)
			}
		}
		endpoint := fmt.Sprintf("https://[%s]", tc.ip)
		if _, err := ParseTarget(context.Background(), staticResolver{}, endpoint, "/backups", "", "", false); err == nil {
			t.Errorf("ParseTarget(%q, allowPrivate=false) succeeded, want error", endpoint)
		}
	}

	// 2) Zoned IPv6 addresses must not bypass Prefix.Contains checks.
	zonedCases := []struct {
		name         string
		ip           string
		allowPrivate bool
	}{
		{"zoned IPv6 IMDS", "fd00:ec2::254%eth0", true},
		{"zoned NAT64 loopback", "64:ff9b::127.0.0.1%eth0", true},
		{"zoned local NAT64", "64:ff9b:1::1%eth0", true},
		{"zoned ULA private", "fc00::1%eth0", false},
		{"zoned docs prefix", "2001:db8::1%eth0", true},
		{"zoned 6to4", "2002:7f00:1::1%eth0", true},
	}
	for _, tc := range zonedCases {
		addr := netip.MustParseAddr(tc.ip)
		if allowedAddress(addr, tc.allowPrivate) {
			t.Errorf("allowedAddress(%s [%s], allowPrivate=%t) = true, want false", tc.name, tc.ip, tc.allowPrivate)
		}
		resolver := staticResolver{"zoned.example": {addr}}
		if _, err := ParseTarget(context.Background(), resolver, "https://zoned.example", "/backups", "", "", tc.allowPrivate); err == nil {
			t.Errorf("ParseTarget(zoned.example -> %s, allowPrivate=%t) succeeded, want error", tc.ip, tc.allowPrivate)
		}
	}
}

func TestWebDAVClientDoesNotFollowRedirectsOrLeakCredentialsDeepHunt(t *testing.T) {
	const secretUser = "webdav-secret-user-991"
	const secretPass = "webdav-super-secret-pass-991"

	origin, err := url.Parse("https://dav.example")
	if err != nil {
		t.Fatal(err)
	}
	target := Target{
		Origin:   origin,
		BasePath: "/pandora",
		username: secretUser,
		password: secretPass,
	}

	// Verify NewWebDAVClient's CheckRedirect stops on 302 (never follows to internal hosts).
	realClient := NewWebDAVClient(target)
	if err := realClient.http.CheckRedirect(&http.Request{}, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect = %v, want http.ErrUseLastResponse", err)
	}

	// Verify 302 response fails Probe without leaking credentials or following redirect.
	redirectHits := 0
	client := &WebDAVClient{
		target: target,
		http: &http.Client{
			CheckRedirect: realClient.http.CheckRedirect,
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				redirectHits++
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": []string{"http://169.254.169.254/latest/meta-data/"}},
					Body:       http.NoBody,
					Request:    req,
				}, nil
			}),
		},
	}
	if err := client.Probe(context.Background()); err == nil {
		t.Fatal("Probe succeeded on 302 redirect")
	} else if strings.Contains(err.Error(), secretUser) || strings.Contains(err.Error(), secretPass) {
		t.Fatalf("Probe error leaked credentials: %v", err)
	}
	if redirectHits != 1 {
		t.Fatalf("redirectHits = %d, want 1", redirectHits)
	}

	// Verify delete network error does not expose raw URL/transport error.
	failingClient := &WebDAVClient{
		target: target,
		http: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("dial tcp 10.9.8.7:443: connect: connection refused for %s", req.URL.String())
			}),
		},
	}
	err = failingClient.delete(context.Background(), "pandora-postgres-20260801T031700Z.dump.age")
	if err == nil {
		t.Fatal("delete unexpectedly succeeded")
	}
	if strings.Contains(err.Error(), "10.9.8.7") || strings.Contains(err.Error(), "dav.example") ||
		strings.Contains(err.Error(), secretUser) || strings.Contains(err.Error(), secretPass) {
		t.Errorf("delete error leaked transport/target details: %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
