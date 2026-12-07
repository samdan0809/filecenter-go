// Package webdav 基于 safefs 的最小 WebDAV 服务端（RFC4918 Class 1 常用子集），
// 纯标准库实现：OPTIONS / GET / HEAD / PUT / DELETE / MKCOL / MOVE / COPY /
// PROPFIND(Depth 0|1) / PROPPATCH(空实现)。LOCK/UNLOCK 返回 405。
package webdav

import (
	"context"
	"encoding/xml"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"filecenter/internal/safefs"
)

// Access 是从请求上下文取出的当前调用者权限（由 server 认证中间件注入）。
type Access struct {
	User    string
	Admin   bool
	RW      bool
	AllRoot bool
	Roots   map[string]bool // 小写别名白名单；AllRoot/Admin 时忽略
}

type accessKey struct{}

func ContextWithAccess(ctx context.Context, a *Access) context.Context {
	return context.WithValue(ctx, accessKey{}, a)
}

func AccessFrom(ctx context.Context) (*Access, bool) {
	a, ok := ctx.Value(accessKey{}).(*Access)
	return a, ok
}

// access 取调用者权限（ServeHTTP 已保证存在）。
func access(ctx context.Context) *Access {
	a, _ := AccessFrom(ctx)
	return a
}

// allowRoot 判断当前调用者能否访问某共享目录（单根模式 idx=-1 恒允许）。
func (h *Handler) allowRoot(a *Access, idx int) bool {
	if a == nil {
		return false
	}
	if idx < 0 { // 单根模式
		return true
	}
	if a.Admin || a.AllRoot {
		return true
	}
	if idx >= len(h.fs.Roots) {
		return false
	}
	return a.Roots[strings.ToLower(h.fs.Roots[idx].Alias)]
}

type Options struct {
	MountPath       string // 挂载前缀，如 "/dav"
	AllowCopy       bool
	DeleteRecursive bool
	MaxUploadSize   int64
	WriteEnabled    bool // false = 只读模式（拒绝 PUT/MKCOL/DELETE/MOVE/COPY）
}

type Handler struct {
	fs   *safefs.FS
	opts Options
}

func NewHandler(fs *safefs.FS, opts Options) *Handler {
	if opts.MountPath == "" {
		opts.MountPath = "/dav"
	}
	return &Handler{fs: fs, opts: opts}
}

// fsErrStatus 把 safefs 错误映射为 WebDAV/HTTP 状态码。
func fsErrStatus(err error) int {
	switch {
	case errors.Is(err, safefs.ErrEscape), errors.Is(err, safefs.ErrSymlink):
		return http.StatusForbidden
	case errors.Is(err, safefs.ErrBadPath):
		return http.StatusBadRequest
	case errors.Is(err, safefs.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, safefs.ErrExists):
		return http.StatusMethodNotAllowed
	case errors.Is(err, safefs.ErrNoParent), errors.Is(err, safefs.ErrNotEmpty):
		return http.StatusConflict
	case errors.Is(err, safefs.ErrCrossRoot):
		return http.StatusConflict
	case errors.Is(err, safefs.ErrVirtualRoot):
		return http.StatusMethodNotAllowed
	case errors.Is(err, safefs.ErrNotDir):
		return http.StatusMethodNotAllowed
	default:
		return http.StatusInternalServerError
	}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	webPath := strings.TrimPrefix(r.URL.Path, h.opts.MountPath)
	if webPath == "" {
		webPath = "/"
	}
	a, ok := AccessFrom(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !h.opts.WriteEnabled {
		switch r.Method {
		case "PUT", "POST", "MKCOL", "MOVE", "COPY", "LOCK":
			http.Error(w, "read-only", http.StatusMethodNotAllowed)
			return
		}
	}
	if !a.Admin && !a.RW {
		switch r.Method {
		case "PUT", "POST", "MKCOL", "DELETE", "MOVE", "COPY", "LOCK":
			http.Error(w, "只读用户", http.StatusForbidden)
			return
		}
	}
	switch r.Method {
	case "OPTIONS":
		h.options(w)
	case "GET", "HEAD":
		h.get(w, r, webPath, r.Method == "HEAD")
	case "PUT":
		h.put(w, r, webPath)
	case "MKCOL":
		h.mkcol(w, r, webPath)
	case "DELETE":
		h.delete(w, r, webPath)
	case "MOVE":
		h.move(w, r, webPath)
	case "COPY":
		h.copy(w, r, webPath)
	case "PROPFIND":
		h.propfind(w, r, webPath)
	case "PROPPATCH":
		h.proppatch(w)
	case "LOCK", "UNLOCK":
		w.Header().Set("Allow", allowedMethods(h.opts.AllowCopy))
		http.Error(w, "lock unsupported", http.StatusMethodNotAllowed)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func allowedMethods(allowCopy bool) string {
	m := "OPTIONS, GET, HEAD, PUT, DELETE, MKCOL, MOVE, PROPFIND, PROPPATCH"
	if allowCopy {
		m += ", COPY"
	}
	return m
}

func (h *Handler) options(w http.ResponseWriter) {
	w.Header().Set("DAV", "1, 2")
	w.Header().Set("MS-Author-Via", "DAV")
	w.Header().Set("Allow", allowedMethods(h.opts.AllowCopy))
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request, webPath string, head bool) {
	idx, abs, err := h.fs.ResolveFull(webPath)
	if err != nil {
		http.Error(w, err.Error(), fsErrStatus(err))
		return
	}
	if !h.allowRoot(access(r.Context()), idx) {
		http.Error(w, "无权访问该共享目录", http.StatusForbidden)
		return
	}
	fp, info, err := h.fs.Open(abs)
	if err != nil {
		code := fsErrStatus(err)
		if errors.Is(err, safefs.ErrNotDir) {
			code = http.StatusMethodNotAllowed
		}
		http.Error(w, err.Error(), code)
		return
	}
	defer fp.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Accept-Ranges", "bytes")
	if head {
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size, 10))
		w.Header().Set("Last-Modified", time.Unix(info.ModTime, 0).UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
		return
	}
	http.ServeContent(w, r, info.Name, time.Unix(info.ModTime, 0), fp)
}

func (h *Handler) put(w http.ResponseWriter, r *http.Request, webPath string) {
	if webPath == "/" || strings.HasSuffix(webPath, "/") {
		http.Error(w, "不能 PUT 到目录", http.StatusBadRequest)
		return
	}
	idx, abs, err := h.fs.ResolveFull(webPath)
	if err != nil {
		http.Error(w, err.Error(), fsErrStatus(err))
		return
	}
	if !h.allowRoot(access(r.Context()), idx) {
		http.Error(w, "无权访问该共享目录", http.StatusForbidden)
		return
	}
	if h.fs.Multi() && h.fs.IsRootDir(abs) {
		http.Error(w, "共享目录本身不可写入", http.StatusMethodNotAllowed)
		return
	}
	if r.ContentLength >= 0 && h.opts.MaxUploadSize > 0 && r.ContentLength > h.opts.MaxUploadSize {
		http.Error(w, "超过上传上限", http.StatusRequestEntityTooLarge)
		return
	}
	n, err := h.fs.Put(abs, r.Body, h.opts.MaxUploadSize)
	if err != nil {
		code := fsErrStatus(err)
		if strings.Contains(err.Error(), "超过上传上限") {
			code = http.StatusRequestEntityTooLarge
		}
		http.Error(w, err.Error(), code)
		return
	}
	w.Header().Set("Content-Length", "0")
	http.Error(w, "", http.StatusCreated)
	_ = n
}

func (h *Handler) mkcol(w http.ResponseWriter, r *http.Request, webPath string) {
	idx, abs, err := h.fs.ResolveFull(webPath)
	if err != nil {
		http.Error(w, err.Error(), fsErrStatus(err))
		return
	}
	if !h.allowRoot(access(r.Context()), idx) {
		http.Error(w, "无权访问该共享目录", http.StatusForbidden)
		return
	}
	if h.fs.Multi() && h.fs.IsRootDir(abs) {
		http.Error(w, "共享目录已存在", http.StatusMethodNotAllowed)
		return
	}
	if err := h.fs.Mkdir(abs); err != nil {
		http.Error(w, err.Error(), fsErrStatus(err))
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func (h *Handler) delete(w http.ResponseWriter, r *http.Request, webPath string) {
	idx, abs, err := h.fs.ResolveFull(webPath)
	if err != nil {
		http.Error(w, err.Error(), fsErrStatus(err))
		return
	}
	if !h.allowRoot(access(r.Context()), idx) {
		http.Error(w, "无权访问该共享目录", http.StatusForbidden)
		return
	}
	if h.fs.Multi() && h.fs.IsRootDir(abs) {
		http.Error(w, "共享目录本身不可删除", http.StatusMethodNotAllowed)
		return
	}
	recursive := h.opts.DeleteRecursive
	if d := r.Header.Get("Depth"); d == "0" {
		recursive = false
	}
	if err := h.fs.Remove(abs, recursive); err != nil {
		http.Error(w, err.Error(), fsErrStatus(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// resolveDestination 解析 Destination 头为根内绝对路径，并返回所属共享目录索引。
func (h *Handler) resolveDestination(r *http.Request) (int, string, error) {
	dst := r.Header.Get("Destination")
	if dst == "" {
		return -1, "", safefs.ErrBadPath
	}
	var p string
	if u, err := url.Parse(dst); err == nil && u.Host != "" {
		p = u.Path
	} else if u, err := url.ParseRequestURI(dst); err == nil {
		p = u.Path
	} else {
		return -1, "", safefs.ErrBadPath
	}
	if !strings.HasPrefix(p, h.opts.MountPath) {
		return -1, "", safefs.ErrEscape
	}
	web := strings.TrimPrefix(p, h.opts.MountPath)
	if web == "" {
		web = "/"
	}
	idx, abs, err := h.fs.ResolveFull(web)
	if err != nil {
		return -1, "", err
	}
	if h.fs.Multi() && h.fs.IsRootDir(abs) {
		return -1, "", safefs.ErrVirtualRoot
	}
	return idx, abs, nil
}

func (h *Handler) move(w http.ResponseWriter, r *http.Request, webPath string) {
	srcIdx, src, err := h.fs.ResolveFull(webPath)
	if err != nil {
		http.Error(w, err.Error(), fsErrStatus(err))
		return
	}
	a := access(r.Context())
	if !h.allowRoot(a, srcIdx) {
		http.Error(w, "无权访问该共享目录", http.StatusForbidden)
		return
	}
	if h.fs.Multi() && h.fs.IsRootDir(src) {
		http.Error(w, "共享目录本身不可移动", http.StatusMethodNotAllowed)
		return
	}
	dstIdx, dst, err := h.resolveDestination(r)
	if err != nil {
		http.Error(w, err.Error(), fsErrStatus(err))
		return
	}
	if !h.allowRoot(a, dstIdx) {
		http.Error(w, "无权访问目标共享目录", http.StatusForbidden)
		return
	}
	if h.fs.Multi() && srcIdx != dstIdx {
		http.Error(w, safefs.ErrCrossRoot.Error(), http.StatusConflict)
		return
	}
	overwrite := strings.EqualFold(r.Header.Get("Overwrite"), "t")
	if err := h.fs.Move(src, dst, overwrite); err != nil {
		code := fsErrStatus(err)
		if errors.Is(err, safefs.ErrExists) {
			code = http.StatusPreconditionFailed // 412: Overwrite=F 且目标存在
		}
		http.Error(w, err.Error(), code)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func (h *Handler) copy(w http.ResponseWriter, r *http.Request, webPath string) {
	if !h.opts.AllowCopy {
		http.Error(w, "COPY 未启用", http.StatusMethodNotAllowed)
		return
	}
	srcIdx, src, err := h.fs.ResolveFull(webPath)
	if err != nil {
		http.Error(w, err.Error(), fsErrStatus(err))
		return
	}
	ca := access(r.Context())
	if !h.allowRoot(ca, srcIdx) {
		http.Error(w, "无权访问该共享目录", http.StatusForbidden)
		return
	}
	if h.fs.Multi() && h.fs.IsRootDir(src) {
		http.Error(w, "共享目录本身不可复制", http.StatusMethodNotAllowed)
		return
	}
	dstIdx, dst, err := h.resolveDestination(r)
	if err != nil {
		http.Error(w, err.Error(), fsErrStatus(err))
		return
	}
	if !h.allowRoot(ca, dstIdx) {
		http.Error(w, "无权访问目标共享目录", http.StatusForbidden)
		return
	}
	if h.fs.Multi() && srcIdx != dstIdx {
		http.Error(w, safefs.ErrCrossRoot.Error(), http.StatusConflict)
		return
	}
	if err := h.fs.Copy(src, dst); err != nil {
		http.Error(w, err.Error(), fsErrStatus(err))
		return
	}
	w.WriteHeader(http.StatusCreated)
}

// ---------- PROPFIND ----------

type xmlPropStat struct {
	Href       string    `xml:"D:href"`
	Properties []xmlProp `xml:"D:prop"`
	Status     string    `xml:"D:status"`
}

type xmlProp struct {
	Inner string `xml:",innerxml"`
}

type xmlResponse struct {
	XMLName xml.Name      `xml:"D:multistatus"`
	Space   string        `xml:"xmlns:D,attr"`
	Resp    []xmlPropStat `xml:"D:response"`
}

// href 生成 WebDAV href：挂载前缀 + 逐段 URL 转义。
func (h *Handler) href(webPath string, isDir bool) string {
	segs := strings.Split(strings.TrimPrefix(webPath, "/"), "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	out := h.opts.MountPath + "/" + strings.Join(segs, "/")
	if isDir && !strings.HasSuffix(out, "/") {
		out += "/"
	}
	return out
}

func (h *Handler) propEntry(webPath string, info *safefs.Info) xmlPropStat {
	isDir := info.IsDir
	href := h.href(webPath, isDir)
	modTime := time.Unix(info.ModTime, 0).UTC().Format(http.TimeFormat)
	var props []xmlProp
	props = append(props,
		xmlProp{`<D:displayname>` + xmlEscapeString(info.Name) + `</D:displayname>`},
		xmlProp{`<D:resourcetype>` + resourcetype(isDir) + `</D:resourcetype>`},
		xmlProp{`<D:getlastmodified>` + modTime + `</D:getlastmodified>`},
		xmlProp{`<D:creationdate>` + modTime + `</D:creationdate>`},
	)
	if !isDir {
		props = append(props,
			xmlProp{`<D:getcontentlength>` + strconv.FormatInt(info.Size, 10) + `</D:getcontentlength>`},
			xmlProp{`<D:getcontenttype>application/octet-stream</D:getcontenttype>`},
		)
	}
	return xmlPropStat{Href: href, Properties: props, Status: "HTTP/1.1 200 OK"}
}

func resourcetype(isDir bool) string {
	if isDir {
		return `<D:collection/>`
	}
	return ``
}

func xmlEscapeString(s string) string {
	var b strings.Builder
	if err := xml.EscapeText(&b, []byte(s)); err != nil {
		return s
	}
	return b.String()
}

func (h *Handler) propfind(w http.ResponseWriter, r *http.Request, webPath string) {
	depth := r.Header.Get("Depth")
	if depth == "" {
		depth = "infinity"
	}
	if depth == "infinity" {
		depth = "1" // 决策 Q3：infinity 按 1 处理，客户端逐级遍历
	}
	// 多根模式：虚拟根 "/" 列出当前用户有权访问的共享目录
	if h.fs.Multi() && (webPath == "/" || webPath == "") {
		a := access(r.Context())
		resp := xmlResponse{Space: "DAV:"}
		resp.Resp = append(resp.Resp, h.propEntry("/", &safefs.Info{Name: "root", IsDir: true}))
		for i, rt := range h.fs.Roots {
			if !h.allowRoot(a, i) {
				continue
			}
			var mt int64
			if fi, e := h.fs.Stat(rt.Path); e == nil {
				mt = fi.ModTime
			}
			resp.Resp = append(resp.Resp, h.propEntry("/"+rt.Alias, &safefs.Info{Name: rt.Alias, IsDir: true, ModTime: mt}))
		}
		w.Header().Set("Content-Type", `application/xml; charset="utf-8"`)
		w.WriteHeader(207)
		enc := xml.NewEncoder(w)
		enc.Indent("", "  ")
		_ = enc.Encode(resp)
		return
	}
	idx, abs, err := h.fs.ResolveFull(webPath)
	if err != nil {
		http.Error(w, err.Error(), fsErrStatus(err))
		return
	}
	if !h.allowRoot(access(r.Context()), idx) {
		http.Error(w, "无权访问该共享目录", http.StatusForbidden)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), fsErrStatus(err))
		return
	}
	info, err := h.fs.Stat(abs)
	if err != nil {
		http.Error(w, err.Error(), fsErrStatus(err))
		return
	}
	resp := xmlResponse{Space: "DAV:"}
	resp.Resp = append(resp.Resp, h.propEntry(webPath, info))
	if info.IsDir && depth == "1" {
		children, err := h.fs.ReadDir(abs)
		if err != nil {
			http.Error(w, err.Error(), fsErrStatus(err))
			return
		}
		for _, c := range children {
			childWeb := path.Join(webPath, c.Name)
			resp.Resp = append(resp.Resp, h.propEntry(childWeb, c))
		}
	}
	w.Header().Set("Content-Type", `application/xml; charset="utf-8"`)
	w.WriteHeader(207)
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	_ = enc.Encode(resp)
}

func (h *Handler) proppatch(w http.ResponseWriter) {
	// 空实现：返回 207，不存储任何自定义属性
	w.Header().Set("Content-Type", `application/xml; charset="utf-8"`)
	w.WriteHeader(207)
	_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>` +
		`<D:multistatus xmlns:D="DAV:"></D:multistatus>`))
}
