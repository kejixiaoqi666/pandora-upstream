package outbound

import (
	"crypto/x509"
	"errors"
	"fmt"
	"testing"

	hy3client "github.com/aegispanel/nodeagent/hy3wire/client"
	"github.com/sagernet/quic-go"
)

func TestHY3SafeErrors(t *testing.T) {
	for _, tc := range []struct{ input, want error }{
		{fmt.Errorf("secret-fixture: %w", hy3client.ErrAuthFailed), ErrHY3Auth},
		{x509.HostnameError{Host: "secret-fixture"}, ErrHY3TLS},
		{&quic.TransportError{ErrorCode: 0x12a, ErrorMessage: "secret-fixture"}, ErrHY3TLS},
		{errors.New("secret-fixture"), ErrHY3Connect},
	} {
		if got := safeHY3Error(tc.input); got != tc.want {
			t.Fatalf("分类失败: got=%v want=%v", got, tc.want)
		}
	}
}
