// Package gui 提供"可视化客户端"：在本地 127.0.0.1 起一个迷你代理，
// 浏览器打开即是文件管理器。页面同域访问 /proxy/*，由本代理转发到中心节点
// /dav/* 并自动注入 Basic 认证（凭据来自 client.yaml 站点或命令行）。
package gui

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

//go:embed fs
var pageFS embed.FS

// Target 一个可连接的中心站点。
type Target struct {
	Name   string
	Server string
	User   string
	Token  string
}

// Options gui 启动参数。Sites 为可切换站点（至少含当前连接）。
type Options struct {
	Port        int  // 0 = 随机空闲端口
	Silent      bool // 不自动拉起浏览器
	Sites       []Target
	DefaultSite string
}

type GUI struct {
	opt    Options
	mu     sync.RWMutex
	current *Target
	proxies map[string]*httputil.ReverseProxy
}

// Run 启动本地 GUI 服务并阻塞；ctx 取消时退出。
func Run(ctx context.Context, opt Options) error {
	if len(opt.Sites) == 0 {
		return fmt.Errorf("gui 需要至少一个站点（--server/--token 或 client.yaml）")
	}
	g := &GUI{opt: opt, proxies: map[string]*httputil.ReverseProxy{}}
	g.current = g.find(opt.DefaultSite)

	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", opt.Port))
	if err != nil {
		return fmt.Errorf("监听回环地址失败: %w", err)
	}
	addr := fmt.Sprintf("http://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port)

	mux := http.NewServeMux()
	staticFS, _ := fs.Sub(pageFS, "fs")
	mux.Handle("/", http.FileServerFS(staticFS))
	mux.HandleFunc("GET /api/local/sites", g.listSites)
	mux.HandleFunc("POST /api/local/switch", g.switchSite)
	mux.Handle("/proxy/", g.proxy())

	srv := &http.Server{Handler: mux, BaseContext: func(net.Listener) context.Context { return ctx }}
	fmt.Printf("filecenter 可视化客户端: %s  （中心: %s 站点: %s）\n", addr, g.current.Server, g.current.Name)
	fmt.Println("关闭此窗口或按 Ctrl+C 退出")

	if !opt.Silent {
		go openBrowser(addr)
	}
	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()
	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutCtx)
	case err := <-errCh:
		return err
	}
}

func (g *GUI) find(name string) *Target {
	for i := range g.opt.Sites {
		if strings.EqualFold(g.opt.Sites[i].Name, name) {
			return &g.opt.Sites[i]
		}
	}
	return &g.opt.Sites[0]
}

func (g *GUI) cur() *Target {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.current
}

func (g *GUI) listSites(w http.ResponseWriter, r *http.Request) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	type sv struct {
		Name   string `json:"name"`
		Server string `json:"server"`
		Active bool   `json:"active"`
	}
	out := make([]sv, 0, len(g.opt.Sites))
	for _, s := range g.opt.Sites {
		out = append(out, sv{s.Name, s.Server, g.current != nil && s.Name == g.current.Name})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "sites": out})
}

func (g *GUI) switchSite(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Site string `json:"site"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil || body.Site == "" {
		http.Error(w, `{"ok":false,"error":"缺少 site"}`, http.StatusBadRequest)
		return
	}
	g.mu.Lock()
	t := g.find(body.Site)
	if t.Name != body.Site && !strings.EqualFold(t.Name, body.Site) {
		g.mu.Unlock()
		http.Error(w, `{"ok":false,"error":"站点不存在"}`, http.StatusBadRequest)
		return
	}
	g.current = t
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

// proxy 把 /proxy/<web路径> 转发到 <中心>/dav/<web路径>，注入认证。
func (g *GUI) proxy() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t := g.cur()
		p := g.proxyFor(t)
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/proxy")
		p.ServeHTTP(w, r)
	})
}

func (g *GUI) proxyFor(t *Target) *httputil.ReverseProxy {
	key := t.Server
	g.mu.RLock()
	p, ok := g.proxies[key]
	g.mu.RUnlock()
	if ok {
		return p
	}
	remote, err := url.Parse(strings.TrimSuffix(t.Server, "/") + "/dav")
	if err != nil {
		remote = nil
	}
	p = &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = remote.Scheme
			req.URL.Host = remote.Host
			base := remote.Path
			req.URL.Path = base + req.URL.Path // req.URL.Path 已是 /proxy 之后的 web 路径
			if t.User != "" {
				req.SetBasicAuth(t.User, t.Token)
			} else {
				req.SetBasicAuth("filecenter", t.Token)
			}
			// Destination 头：本地绝对 URL → 中心 /dav URL
			if d := req.Header.Get("Destination"); d != "" {
				if du, e := url.Parse(d); e == nil {
					web := strings.TrimPrefix(du.Path, "/proxy")
					req.Header.Set("Destination", remote.Scheme+"://"+remote.Host+base+web)
				}
			}
			req.Host = remote.Host
		},
		FlushInterval: -1, // 流式传输（大文件/进度）不缓冲
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, fmt.Sprintf(`{"ok":false,"error":%q}`, "连接中心失败: "+err.Error()), http.StatusBadGateway)
		},
	}
	g.mu.Lock()
	g.proxies[key] = p
	g.mu.Unlock()
	return p
}

func openBrowser(addr string) {
	time.Sleep(300 * time.Millisecond)
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", addr)
	case "darwin":
		cmd = exec.Command("open", addr)
	default:
		cmd = exec.Command("xdg-open", addr)
	}
	_ = cmd.Start()
}
