// Package server 组装 WebDAV 端点、认证、WebUI、状态端点与访问日志。
package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"filecenter/internal/config"
	"filecenter/internal/safefs"
	"filecenter/internal/users"
	"filecenter/internal/webdav"
)

//go:embed fs
var uiFS embed.FS

var Version = "0.1.0"

type Server struct {
	cfg      *config.Config
	fs       *safefs.FS
	users    *users.Store
	start    time.Time
	log      *log.Logger
	sessMu   sync.Mutex
	sessions map[string]*webdav.Access // WebUI 会话 cookie → 身份权限
	active   atomic.Int64
}

func New(cfg *config.Config) (*Server, error) {
	var rootFS *safefs.FS
	var err error
	if cfg.Multi() {
		rs := make([]safefs.Root, 0, len(cfg.Roots))
		for _, r := range cfg.Roots {
			rs = append(rs, safefs.Root{Alias: r.Alias, Path: r.Path})
		}
		rootFS, err = safefs.NewMulti(rs)
	} else {
		rootFS, err = safefs.New(cfg.Root)
	}
	if err != nil {
		return nil, err
	}
	var out io.Writer = os.Stdout
	if cfg.LogFile != "" {
		f, err := os.OpenFile(cfg.LogFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, fmt.Errorf("打开日志文件失败: %w", err)
		}
		out = io.MultiWriter(os.Stdout, f)
	}
	store, err := users.NewStore(cfg.UsersFile)
	if err != nil {
		return nil, err
	}
	return &Server{
		cfg:      cfg,
		fs:       rootFS,
		users:    store,
		start:    time.Now(),
		log:      log.New(out, "", log.LstdFlags),
		sessions: map[string]*webdav.Access{},
	}, nil
}

// Run 启动服务并阻塞，ctx 取消时优雅退出。
func (s *Server) Run(ctx context.Context) error {
	// 启动清理遗留上传临时文件
	if n, err := s.fs.CleanStaleTemp(func(msg string) { s.log.Println("WARN", msg) }); err == nil && n > 0 {
		s.log.Printf("已清理 %d 个遗留上传临时文件", n)
	}

	mux := http.NewServeMux()
	dav := webdav.NewHandler(s.fs, webdav.Options{
		MountPath:       "/dav",
		AllowCopy:       s.cfg.AllowCopy,
		DeleteRecursive: s.cfg.DeleteRecursive,
		MaxUploadSize:   s.cfg.MaxUploadSize,
		WriteEnabled:    s.cfg.ClientWrite,
	})
	mux.Handle("/dav/", s.auth(dav))
	mux.Handle("/dav", s.redirectDav())
	mux.HandleFunc("POST /login", s.login)
	mux.Handle("POST /logout", s.authFunc(s.logout))
	mux.Handle("GET /api/status", s.authFunc(s.status))
	mux.Handle("GET /api/users", s.adminOnly(s.usersList))
	mux.Handle("POST /api/users", s.adminOnly(s.usersSave))
	mux.Handle("POST /api/users/delete", s.adminOnly(s.usersDelete))
	mux.HandleFunc("GET /healthz", s.healthz)
	staticFS, _ := fs.Sub(uiFS, "fs")
	mux.Handle("/", http.FileServerFS(staticFS))

	srv := &http.Server{
		Handler: s.accessLog(mux),
		BaseContext: func(_ net.Listener) context.Context {
			return ctx
		},
	}
	ln, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return fmt.Errorf("监听 %s 失败: %w", s.cfg.Listen, err)
	}
	if host, _, _ := net.SplitHostPort(s.cfg.Listen); host == "" || host == "0.0.0.0" || host == "::" || host == "*" {
		s.log.Printf("安全提示: 监听在 %s，局域网内均可访问，请确认口令强度足够", s.cfg.Listen)
	}
	s.log.Printf("filecenter %s 已启动: http://%s  root=%s  WebDAV=/dav/", Version, s.cfg.Listen, s.cfg.RootDesc())

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()
	select {
	case <-ctx.Done():
		s.log.Println("收到退出信号，等待进行中的传输完成（最多 15s）...")
		shutCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return srv.Shutdown(shutCtx)
	case err := <-errCh:
		return err
	}
}

// ---------- 认证 ----------

func (s *Server) checkToken(token string) bool {
	return subtle.ConstantTimeCompare([]byte(token), []byte(s.cfg.Token)) == 1
}

// identify 从请求解析调用者身份：Basic（token=管理员，或 用户名+密码=用户）或会话 cookie。
func (s *Server) identify(r *http.Request) *webdav.Access {
	if user, pass, ok := r.BasicAuth(); ok {
		if s.checkToken(pass) {
			name := user
			if name == "" {
				name = "admin"
			}
			return &webdav.Access{User: name, Admin: true, RW: true, AllRoot: true}
		}
		if u := s.users.Check(user, pass); u != nil {
			return accessForUser(u)
		}
		return nil
	}
	if c, err := r.Cookie("fc_session"); err == nil {
		s.sessMu.Lock()
		a := s.sessions[c.Value]
		s.sessMu.Unlock()
		return a
	}
	return nil
}

func accessForUser(u *users.User) *webdav.Access {
	a := &webdav.Access{User: u.Name, RW: u.RW, AllRoot: u.AllRoot(), Roots: map[string]bool{}}
	for _, r := range u.Roots {
		a.Roots[strings.ToLower(r)] = true
	}
	return a
}

// auth 包装：认证 + 把身份权限注入上下文，供 WebDAV 执行点使用。
func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := s.identify(r)
		if a == nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="filecenter"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		s.active.Add(1)
		defer s.active.Add(-1)
		next.ServeHTTP(w, r.WithContext(webdav.ContextWithAccess(r.Context(), a)))
	})
}

func (s *Server) authFunc(fn http.HandlerFunc) http.Handler {
	return s.auth(fn)
}

// adminOnly 在 auth 之上再要求管理员。
func (s *Server) adminOnly(fn http.HandlerFunc) http.Handler {
	return s.authFunc(func(w http.ResponseWriter, r *http.Request) {
		a, _ := webdav.AccessFrom(r.Context())
		if a == nil || !a.Admin {
			http.Error(w, `{"ok":false,"error":"需要管理员"}`, http.StatusForbidden)
			return
		}
		fn(w, r)
	})
}

func (s *Server) redirectDav() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dav/", http.StatusTemporaryRedirect)
	})
}

// login 接受表单 username+token（用户名可空：token 即管理员口令），签发会话 cookie。
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	token := r.FormValue("token")
	username := strings.TrimSpace(r.FormValue("username"))
	if token == "" {
		if u, pass, ok := r.BasicAuth(); ok {
			token, username = pass, u
		}
	}
	if token == "" {
		http.Error(w, `{"ok":false,"error":"缺少口令"}`, http.StatusUnauthorized)
		return
	}
	var access *webdav.Access
	if s.checkToken(token) {
		if username == "" {
			username = "admin"
		}
		access = &webdav.Access{User: username, Admin: true, RW: true, AllRoot: true}
	} else if username != "" {
		if u := s.users.Check(username, token); u != nil {
			access = accessForUser(u)
		}
	}
	if access == nil {
		http.Error(w, `{"ok":false,"error":"用户名或口令错误"}`, http.StatusUnauthorized)
		return
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		http.Error(w, `{"ok":false,"error":"服务器随机数失败"}`, http.StatusInternalServerError)
		return
	}
	sess := hex.EncodeToString(buf)
	s.sessMu.Lock()
	s.sessions[sess] = access
	s.sessMu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name:     "fc_session",
		Value:    sess,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   86400,
	})
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie("fc_session"); err == nil {
		s.sessMu.Lock()
		delete(s.sessions, c.Value)
		s.sessMu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: "fc_session", Value: "", Path: "/", MaxAge: -1})
	w.WriteHeader(http.StatusNoContent)
}

// ---------- 端点 ----------

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"ok":true,"app":"filecenter","version":%q,"uptime_s":%d}`,
		Version, int64(time.Since(s.start).Seconds()))
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	bytes, files, _ := s.fs.DiskUsage(200000)
	a, _ := webdav.AccessFrom(r.Context())
	user, isAdmin := "", false
	if a != nil {
		user, isAdmin = a.User, a.Admin
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"version":%q,"root":%q,"uptime_s":%d,"active_requests":%d,"disk_bytes":%d,"disk_files":%d,"write_enabled":%t,"user":%q,"is_admin":%t}`,
		Version, s.cfg.RootDesc(), int64(time.Since(s.start).Seconds()), s.active.Load(), bytes, files, s.cfg.ClientWrite, user, isAdmin)
}

// ---------- 用户管理 API（仅管理员） ----------

func (s *Server) usersList(w http.ResponseWriter, r *http.Request) {
	list := s.users.List()
	var b strings.Builder
	b.WriteString(`{"ok":true,"users":[`)
	for i, u := range list {
		if i > 0 {
			b.WriteByte(',')
		}
		roots, _ := json.Marshal(u.Roots)
		fmt.Fprintf(&b, `{"name":%q,"rw":%t,"roots":%s}`, u.Name, u.RW, string(roots))
	}
	b.WriteString(`]}`)
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, b.String())
}

func (s *Server) usersSave(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name  string   `json:"name"`
		Pass  string   `json:"pass"`
		RW    bool     `json:"rw"`
		Roots []string `json:"roots"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil {
		http.Error(w, `{"ok":false,"error":"请求体不是合法 JSON"}`, http.StatusBadRequest)
		return
	}
	u := &users.User{Name: strings.TrimSpace(body.Name), Pass: body.Pass, RW: body.RW, Roots: body.Roots}
	if err := s.users.Upsert(u); err != nil {
		http.Error(w, fmt.Sprintf(`{"ok":false,"error":%q}`, err.Error()), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"ok":true}`)
}

func (s *Server) usersDelete(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil || body.Name == "" {
		http.Error(w, `{"ok":false,"error":"缺少 name"}`, http.StatusBadRequest)
		return
	}
	if err := s.users.Delete(body.Name); err != nil {
		http.Error(w, fmt.Sprintf(`{"ok":false,"error":%q}`, err.Error()), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"ok":true}`)
}

// ---------- 访问日志 ----------

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(sw, r)
		// 日志绝不打印 Authorization/Cookie
		s.log.Printf("%s %s %s -> %d %dB %s",
			clientIP(r), r.Method, redactPath(r.URL.Path), sw.status, sw.bytes, time.Since(start).Round(time.Millisecond))
	})
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// redactPath 防御性处理：日志里不出现控制字符与超长路径。
func redactPath(p string) string {
	p = strings.ReplaceAll(p, "\n", "")
	p = strings.ReplaceAll(p, "\r", "")
	if len(p) > 256 {
		p = p[:256] + "..."
	}
	return p
}
