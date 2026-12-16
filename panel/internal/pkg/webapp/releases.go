package webapp

import (
	"bytes"
	"errors"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/aegispanel/aegis/web"
	"golang.org/x/net/html"
)

// Releases 两个引擎共用。只保留当前和最近使用的一个旧包；再早的标签页从保留目录重新校验加载。
type Releases struct {
	Dir         string
	Build       string
	OnError     func(error)
	mu          sync.Mutex
	active, old *snapshot
	failed      string
	retry       time.Time
}

type snapshot struct {
	*web.Release
	pages map[string]*handler
}

func (s *Releases) For(domain string) Option {
	return func(h *handler) {
		if s.Dir != "" {
			h.releases = s
			h.domain = domain
		}
	}
}

// 整包升级时新程序从嵌入版开始；恢复原程序就恢复原指针。旧标签页共用 releases。
func (s *Releases) pointer() string {
	if s.Build == "" {
		return "current"
	}
	return "current." + s.Build
}

func (s *Releases) current() (*snapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := web.Current(s.Dir, s.pointer())
	if err == nil && id == "" {
		if s.active != nil {
			s.old, s.active = s.active, nil
		}
		s.failed = ""
		return nil, true
	}
	if err == nil && s.active != nil && s.active.ID == id {
		return s.active, true
	}
	if id == s.failed && time.Now().Before(s.retry) {
		return s.active, false
	}
	if err == nil {
		var next *snapshot
		next, err = s.load(id)
		if err == nil {
			s.old, s.active = s.active, next
			s.failed = ""
			return next, true
		}
	}
	// 坏包不能让每个匿名请求都重新读盘、刷日志。首次加载失败则沿用嵌入。
	s.failed, s.retry = id, time.Now().Add(10*time.Second)
	if s.OnError != nil {
		s.OnError(err)
	}
	return s.active, false
}

func (s *Releases) asset(id, name string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil && s.active.ID == id {
		return s.active.Files[name]
	}
	if s.old == nil || s.old.ID != id {
		v, err := s.load(id)
		if err != nil {
			return nil
		}
		s.old = v
	}
	return s.old.Files[name]
}

func (s *Releases) load(id string) (*snapshot, error) {
	r, err := web.Load(s.Dir, id)
	if err != nil {
		return nil, err
	}
	for name, b := range r.Files {
		ext := path.Ext(name)
		if contentTypes[ext] == "" || (ext == ".html" && strings.Contains(name, "/assets/")) || bytes.Contains(b, []byte("/@pandora-dev/")) {
			return nil, errors.New("前端包含不支持的文件或开发代码")
		}
	}
	v := &snapshot{Release: r, pages: make(map[string]*handler)}
	for _, domain := range []string{"admin", "customer"} {
		index := string(r.Files[domain+"/index.html"])
		if !validEntry(index, domain, r.Files) {
			return nil, errors.New(domain + " 前端入口无效")
		}
		page := &handler{}
		page.setIndex([]byte(strings.ReplaceAll(index, "./assets/", "./assets/v/"+id+"/")))
		v.pages[domain] = page
	}
	return v, nil
}

// 只接受现有 Vite 相对引用，保持后台前缀；分包与字体由浏览器相对脚本和样式解析。
func validEntry(index, domain string, files map[string][]byte) bool {
	if strings.Count(index, `<div id="root">`) != 1 || strings.Contains(index, "pandora-placeholder") || !strings.Contains(index, "</head>") {
		return false
	}
	z := html.NewTokenizer(strings.NewReader(index))
	var marked, module, css bool
	for {
		kind := z.Next()
		if kind == html.ErrorToken {
			return marked && module && css
		}
		if kind != html.StartTagToken && kind != html.SelfClosingTagToken {
			continue
		}
		t := z.Token()
		attrs := map[string]string{}
		for _, a := range t.Attr {
			if a.Key == "style" || strings.HasPrefix(a.Key, "on") {
				return false
			}
			if a.Key == "src" || a.Key == "href" {
				if !strings.HasPrefix(a.Val, "./assets/") || files[domain+"/"+a.Val[2:]] == nil {
					return false
				}
			}
			attrs[a.Key] = a.Val
		}
		switch t.Data {
		case "style", "base":
			return false
		case "meta":
			if attrs["name"] == "pandora-app" {
				if marked || attrs["content"] != domain {
					return false
				}
				marked = true
			}
		case "script":
			if !strings.HasSuffix(attrs["src"], ".js") {
				return false
			}
			module = module || attrs["type"] == "module"
		case "link":
			if attrs["rel"] == "stylesheet" {
				if !strings.HasSuffix(attrs["href"], ".css") {
					return false
				}
				css = true
			}
		}
	}
}
