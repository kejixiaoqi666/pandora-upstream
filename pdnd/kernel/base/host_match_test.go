package base

import "testing"

func TestRequestHostMatchesIgnoresPortButNotHostname(t *testing.T) {
	cases := []struct {
		request, want string
		ok            bool
	}{
		{"node.example.com", "node.example.com", true},
		{"node.example.com:8443", "node.example.com", true},
		{"NODE.example.com:443", "node.example.com", true},
		{" node.example.com:80 ", "node.example.com", true},
		{"[2001:db8::1]:8443", "2001:db8::1", true},
		{"[2001:db8::1]", "2001:db8::1", true},
		{"[2001:db8::1]:8443", "[2001:db8::1]", true},
		{"198.51.100.7:10080", "198.51.100.7", true},
		// 没配 host：不检查
		{"anything.example:1", "", true},
		{"", "", true},
		// 配了 host：主机名不同一律拒，端口去掉也救不回来
		{"cdn.example.com:443", "node.example.com", false},
		{"node.example.com.evil.example:443", "node.example.com", false},
		{"", "node.example.com", false},
		{"[2001:db8::2]:443", "2001:db8::1", false},
	}
	for _, c := range cases {
		if got := RequestHostMatches(c.request, c.want); got != c.ok {
			t.Errorf("RequestHostMatches(%q, %q) = %v, want %v", c.request, c.want, got, c.ok)
		}
	}
}
