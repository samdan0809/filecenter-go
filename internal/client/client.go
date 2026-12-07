// Package client 实现 filecenter 客户端：对中心节点的 WebDAV 操作封装。
// 纯标准库，零依赖。
package client

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// 退出码契约（需求 FR-13）
const (
	ExitOK      = 0
	ExitOther   = 1
	ExitAuth    = 2
	ExitNoPath  = 3
	ExitNetwork = 4
)

var (
	ErrAuth    = errors.New("认证失败：口令错误或未提供")
	ErrNoPath  = errors.New("远端路径不存在")
	ErrNetwork = errors.New("网络错误：无法连接中心节点")
)

// ExitCode 把错误映射为 CLI 退出码。
func ExitCode(err error) int {
	switch {
	case err == nil:
		return ExitOK
	case errors.Is(err, ErrAuth):
		return ExitAuth
	case errors.Is(err, ErrNoPath):
		return ExitNoPath
	case errors.Is(err, ErrNetwork):
		return ExitNetwork
	default:
		return ExitOther
	}
}

type Entry struct {
	Name    string
	Path    string // 中心内 Web 路径，如 /a/b.txt
	IsDir   bool
	Size    int64
	ModTime time.Time
}

type Client struct {
	Base     string // http://host:port（无末尾斜杠）
	User     string // Basic 用户名（空 = "filecenter"，口令即管理员 token）
	Token    string
	Mount    string // "/dav"
	hc       *http.Client
}

// ClientFrom 供 main 使用：校验连接参数并构造客户端。
func ClientFrom(server, user, token string) (*Client, error) {
	if server == "" {
		return nil, fmt.Errorf("缺少服务器地址：--server 或 client.yaml 站点")
	}
	if token == "" {
		return nil, fmt.Errorf("缺少口令：--token 或 client.yaml 站点（环境变量 FILECENTER_TOKEN）")
	}
	c, err := New(server, token)
	if err != nil {
		return nil, err
	}
	c.User = user
	return c, nil
}

func New(server, token string) (*Client, error) {
	u, err := url.Parse(server)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("非法服务器地址 %q（示例 http://192.168.1.10:8080）", server)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("服务器地址需以 http:// 或 https:// 开头")
	}
	return &Client{
		Base:  strings.TrimSuffix(server, "/"),
		Token: token,
		Mount: "/dav",
		hc: &http.Client{
			Transport: &http.Transport{
				MaxIdleConnsPerHost: 8,
				Proxy:               http.ProxyFromEnvironment,
			},
			// 不设整体 Timeout：大文件流式传输由调用方 ctx 控制
		},
	}, nil
}

func (c *Client) req(method, webPath string, body io.Reader, hdr map[string]string) (*http.Response, error) {
	u := c.Base + c.Mount + encPath(webPath)
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		return nil, err
	}
	if c.Token != "" {
		req.SetBasicAuth(c.username(), c.Token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNetwork, err)
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		if resp.StatusCode == http.StatusForbidden && method != "MOVE" {
			// 403 也可能是目录锁死拦截，不是口令问题；仅 401 判认证
			return resp, nil
		}
		if resp.StatusCode == http.StatusUnauthorized {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			return nil, ErrAuth
		}
	}
	return resp, nil
}

func (c *Client) username() string {
	if c.User != "" {
		return c.User
	}
	return "filecenter"
}

func encPath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// decPath 逐段 URL 解码（失败保留原样）。
func decPath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if d, err := url.PathUnescape(s); err == nil {
			segs[i] = d
		}
	}
	return strings.Join(segs, "/")
}

// classifyStatus 把非 2xx 转成带语义的错误。
func classifyStatus(resp *http.Response, op string) error {
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return ErrAuth
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s %s", ErrNoPath, op, resp.Request.URL.Path)
	case http.StatusConflict:
		return fmt.Errorf("%s 冲突(409): %s", op, strings.TrimSpace(string(msg)))
	case http.StatusPreconditionFailed:
		return fmt.Errorf("%s 失败: 目标已存在且 Overwrite=F (412)", op)
	default:
		return fmt.Errorf("%s 失败(%d): %s", op, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
}

// Stat 查询单个远端路径。不存在返回 ErrNoPath。
func (c *Client) Stat(webPath string) (*Entry, error) {
	entries, err := c.Propfind(webPath, "0")
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNoPath, webPath)
	}
	return &entries[0], nil
}

// Propfind 列目录（Depth 0/1）。返回条目列表。
func (c *Client) Propfind(webPath, depth string) ([]Entry, error) {
	resp, err := c.req("PROPFIND", webPath, nil, map[string]string{"Depth": depth})
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 207 {
		return nil, classifyStatus(resp, "PROPFIND")
	}
	defer resp.Body.Close()
	var ms struct {
		Responses []struct {
			Href string `xml:"href"`
			Prop struct {
				DisplayName     string `xml:"displayname"`
				GetContentLenth string `xml:"getcontentlength"`
				LastModified    string `xml:"getlastmodified"`
				ResourceType    struct {
					Collection string `xml:"collection"`
				} `xml:"resourcetype"`
			} `xml:"prop"`
			HasCollection bool `xml:"collection"`
		} `xml:"response"`
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if err := xml.Unmarshal(body, &ms); err != nil {
		return nil, fmt.Errorf("解析 PROPFIND 响应失败: %w", err)
	}
	out := make([]Entry, 0, len(ms.Responses))
	for _, r := range ms.Responses {
		p := strings.TrimPrefix(r.Href, c.Mount)
		if p == "" {
			p = "/"
		}
		p = decPath(p) // href 是分段编码的，解码回原始路径（请求时由 encPath 再编码一次）
		isDir := strings.HasSuffix(r.Href, "/") || r.HasCollection ||
			strings.Contains(r.Prop.ResourceType.Collection, "collection")
		out = append(out, Entry{
			Name:    lastSeg(p),
			Path:    p,
			IsDir:   isDir,
			Size:    parseInt(r.Prop.GetContentLenth),
			ModTime: parseHTTPDate(r.Prop.LastModified),
		})
	}
	return out, nil
}

func lastSeg(p string) string {
	p = strings.TrimSuffix(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

func parseInt(s string) int64 {
	var n int64
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return 0
		}
		n = n*10 + int64(ch-'0')
	}
	return n
}

func parseHTTPDate(s string) time.Time {
	for _, layout := range []string{http.TimeFormat, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// Get 下载远端文件到 w；resume>0 时带 Range 续传。返回写入字节数。
func (c *Client) Get(webPath string, w io.Writer, resume int64) (int64, error) {
	hdr := map[string]string{}
	if resume > 0 {
		hdr["Range"] = fmt.Sprintf("bytes=%d-", resume)
	}
	resp, err := c.req("GET", webPath, nil, hdr)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return 0, classifyStatus(resp, "GET")
	}
	n, err := io.Copy(w, resp.Body)
	if err != nil {
		return n, fmt.Errorf("下载中断: %w", err)
	}
	return n, nil
}

// Put 上传（流式；size<0 走 chunked）。
func (c *Client) Put(webPath string, r io.Reader, size int64) error {
	u := c.Base + c.Mount + encPath(webPath)
	req, err := http.NewRequest("PUT", u, r)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.username(), c.Token)
	if size >= 0 {
		req.ContentLength = size
	} else {
		req.ContentLength = -1 // chunked
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNetwork, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrAuth
	}
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return classifyStatus(resp, "PUT")
	}
	return nil
}

func (c *Client) Mkcol(webPath string) error {
	resp, err := c.req("MKCOL", webPath, nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusConflict {
		// 已存在视为成功（幂等）
		return nil
	}
	return classifyStatus(resp, "MKCOL")
}

// Delete 删除；recursive=true 时不带 Depth:0（由服务端配置决定是否允许递归）。
func (c *Client) Delete(webPath string, recursive bool) error {
	hdr := map[string]string{}
	if !recursive {
		hdr["Depth"] = "0"
	}
	resp, err := c.req("DELETE", webPath, nil, hdr)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK {
		return nil
	}
	return classifyStatus(resp, "DELETE")
}

// Move 移动/改名。destination 为中心内 Web 路径。
func (c *Client) Move(src, dst string, overwrite bool) error {
	hdr := map[string]string{
		"Destination": c.Base + c.Mount + encPath(dst),
		"Overwrite":   map[bool]string{true: "T", false: "F"}[overwrite],
	}
	resp, err := c.req("MOVE", src, nil, hdr)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return classifyStatus(resp, "MOVE")
}

// PingStatus 检查连通性与认证：先 /healthz（免认证），再带口令 PROPFIND 根目录。
// 返回 (serverReachable, authOK, err)。
func (c *Client) PingStatus() (bool, bool, error) {
	resp, err := c.hc.Get(c.Base + "/healthz")
	if err != nil {
		return false, false, fmt.Errorf("%w: %v", ErrNetwork, err)
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return true, false, fmt.Errorf("端口可达但 /healthz 返回 %d，可能不是 filecenter 服务", resp.StatusCode)
	}
	_, err = c.Propfind("/", "0")
	if err != nil {
		if errors.Is(err, ErrAuth) {
			return true, false, nil
		}
		return true, false, err
	}
	return true, true, nil
}
