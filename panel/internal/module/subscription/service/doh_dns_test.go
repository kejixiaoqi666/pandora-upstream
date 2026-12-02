package service

import (
	"errors"
	"net/netip"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

// answerCoverDefault 是所有条目都用 dohTTL 的写法，给只看答案内容的用例。
func answerCoverDefault(msg []byte, byName map[string][]netip.Addr) ([]byte, error) {
	return answerCover(msg, byName, dohTTLFor(nil))
}

func dnsQuery(t *testing.T, name string, typ dnsmessage.Type) []byte {
	t.Helper()
	n, err := dnsmessage.NewName(name)
	if err != nil {
		t.Fatal(err)
	}
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 0xbeef, RecursionDesired: true})
	if err := b.StartQuestions(); err != nil {
		t.Fatal(err)
	}
	if err := b.Question(dnsmessage.Question{Name: n, Type: typ, Class: dnsmessage.ClassINET}); err != nil {
		t.Fatal(err)
	}
	out, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func parseReply(t *testing.T, msg []byte) (dnsmessage.Header, []dnsmessage.Resource) {
	t.Helper()
	var p dnsmessage.Parser
	h, err := p.Start(msg)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.SkipAllQuestions(); err != nil {
		t.Fatal(err)
	}
	ans, err := p.AllAnswers()
	if err != nil {
		t.Fatal(err)
	}
	return h, ans
}

func TestAnswerCover(t *testing.T) {
	byName := map[string][]netip.Addr{"cdn.example.org": {netip.MustParseAddr("203.0.113.10")}}

	t.Run("A 记录回地址，ID 与递归位照抄", func(t *testing.T) {
		out, err := answerCoverDefault(dnsQuery(t, "cdn.example.org.", dnsmessage.TypeA), byName)
		if err != nil {
			t.Fatal(err)
		}
		h, ans := parseReply(t, out)
		if h.ID != 0xbeef || !h.Response || !h.RecursionDesired || h.RCode != dnsmessage.RCodeSuccess {
			t.Fatalf("头不对: %+v", h)
		}
		if len(ans) != 1 {
			t.Fatalf("答案数 = %d", len(ans))
		}
		a, ok := ans[0].Body.(*dnsmessage.AResource)
		if !ok || netip.AddrFrom4(a.A) != byName["cdn.example.org"][0] || ans[0].Header.TTL != dohTTL {
			t.Fatalf("答案不对: %+v", ans[0])
		}
	})

	t.Run("大小写不敏感", func(t *testing.T) {
		out, err := answerCoverDefault(dnsQuery(t, "CDN.Example.ORG.", dnsmessage.TypeA), byName)
		if err != nil {
			t.Fatal(err)
		}
		if _, ans := parseReply(t, out); len(ans) != 1 {
			t.Fatalf("答案数 = %d", len(ans))
		}
	})

	t.Run("只有 IPv4 时 AAAA 空答案 NOERROR", func(t *testing.T) {
		out, err := answerCoverDefault(dnsQuery(t, "cdn.example.org.", dnsmessage.TypeAAAA), byName)
		if err != nil {
			t.Fatal(err)
		}
		h, ans := parseReply(t, out)
		if h.RCode != dnsmessage.RCodeSuccess || len(ans) != 0 {
			t.Fatalf("rcode=%v 答案=%d", h.RCode, len(ans))
		}
	})

	t.Run("双栈：A 回 IPv4、AAAA 回 IPv6", func(t *testing.T) {
		dual := map[string][]netip.Addr{"cdn.example.org": {netip.MustParseAddr("203.0.113.10"), netip.MustParseAddr("2001:db8::10")}}
		out, err := answerCoverDefault(dnsQuery(t, "cdn.example.org.", dnsmessage.TypeAAAA), dual)
		if err != nil {
			t.Fatal(err)
		}
		_, ans := parseReply(t, out)
		if len(ans) != 1 {
			t.Fatalf("答案数 = %d", len(ans))
		}
		aaaa, ok := ans[0].Body.(*dnsmessage.AAAAResource)
		if !ok || netip.AddrFrom16(aaaa.AAAA) != dual["cdn.example.org"][1] || ans[0].Header.TTL != dohTTL {
			t.Fatalf("答案不对: %+v", ans[0])
		}
		out, err = answerCoverDefault(dnsQuery(t, "cdn.example.org.", dnsmessage.TypeA), dual)
		if err != nil {
			t.Fatal(err)
		}
		if _, ans := parseReply(t, out); len(ans) != 1 {
			t.Fatalf("A 答案数 = %d", len(ans))
		}
	})

	t.Run("其它类型空答案 NOERROR", func(t *testing.T) {
		out, err := answerCoverDefault(dnsQuery(t, "cdn.example.org.", dnsmessage.TypeTXT), byName)
		if err != nil {
			t.Fatal(err)
		}
		h, ans := parseReply(t, out)
		if h.RCode != dnsmessage.RCodeSuccess || len(ans) != 0 {
			t.Fatalf("rcode=%v 答案=%d", h.RCode, len(ans))
		}
	})

	t.Run("不在表里 NXDOMAIN，不泄露别的名字", func(t *testing.T) {
		out, err := answerCoverDefault(dnsQuery(t, "other.example.org.", dnsmessage.TypeA), byName)
		if err != nil {
			t.Fatal(err)
		}
		h, ans := parseReply(t, out)
		if h.RCode != dnsmessage.RCodeNameError || len(ans) != 0 {
			t.Fatalf("rcode=%v 答案=%d", h.RCode, len(ans))
		}
	})

	t.Run("空表对谁都 NXDOMAIN", func(t *testing.T) {
		out, err := answerCoverDefault(dnsQuery(t, "cdn.example.org.", dnsmessage.TypeA), nil)
		if err != nil {
			t.Fatal(err)
		}
		if h, _ := parseReply(t, out); h.RCode != dnsmessage.RCodeNameError {
			t.Fatalf("rcode=%v", h.RCode)
		}
	})

	t.Run("脏报文被拒", func(t *testing.T) {
		q := dnsQuery(t, "cdn.example.org.", dnsmessage.TypeA)
		resp, _ := answerCoverDefault(q, byName)
		for name, msg := range map[string][]byte{
			"空":     {},
			"太短":    {1, 2, 3},
			"截断":    q[:len(q)-3],
			"是响应报文": resp,
		} {
			if _, err := answerCoverDefault(msg, byName); !errors.Is(err, ErrBadDNS) {
				t.Errorf("%s: err = %v", name, err)
			}
		}
	})
}

func TestDoHURLFor(t *testing.T) {
	cv := map[string]string{"203.0.113.10": "c.example.org"}
	if got := dohURLFor("", "pfx", "tok", "https://p.example.com/pfx/tok", cv); got != "https://p.example.com/pfx/tok/dns-query" {
		t.Fatalf("got %q", got)
	}
	if got := dohURLFor("https://d.example.net/", "pfx", "tok", "https://p.example.com/pfx/tok", cv); got != "https://d.example.net/pfx/tok/dns-query" {
		t.Fatalf("配了 DoH 前缀时订阅链接的域名不该出现：%q", got)
	}
	if dohURLFor("", "pfx", "tok", "https://p.example.com/pfx/tok", nil) != "" || dohURLFor("", "pfx", "tok", "", cv) != "" {
		t.Fatal("没有伪装域名或没有订阅链接时不该给 DoH 地址")
	}
}
