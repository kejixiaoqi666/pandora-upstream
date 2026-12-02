package render

import "testing"

func TestApplyHostRewritesCopyOnly(t *testing.T) {
	shared := []Node{{Name: "a", Host: "Old.Example.com"}, {Name: "b", Host: "keep.example.com"}}
	r := Request{Nodes: shared, HostRewrites: map[string]string{"old.example.com": "new.example.com"}}
	rc := prepare(r)
	if rc.nodes[0].Host != "new.example.com" || rc.nodes[1].Host != "keep.example.com" {
		t.Fatalf("hosts: %q %q", rc.nodes[0].Host, rc.nodes[1].Host)
	}
	if shared[0].Host != "Old.Example.com" {
		t.Fatalf("共享节点被改: %q", shared[0].Host)
	}
}

func TestApplyHostRewritesNoChain(t *testing.T) {
	nodes := []Node{{Host: "a.example.com"}}
	applyHostRewrites(nodes, map[string]string{"a.example.com": "b.example.com", "b.example.com": "c.example.com"})
	if nodes[0].Host != "b.example.com" {
		t.Fatalf("不应链式替换: %q", nodes[0].Host)
	}
}
