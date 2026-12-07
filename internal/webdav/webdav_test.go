package webdav

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"filecenter/internal/safefs"
)

func newTestServer(t *testing.T) (*httptest.Server, *safefs.FS) {
	t.Helper()
	return newTestServerAccess(t, &Access{User: "test", Admin: true, RW: true, AllRoot: true})
}

func newTestServerAccess(t *testing.T, a *Access) (*httptest.Server, *safefs.FS) {
	t.Helper()
	root := t.TempDir()
	fs, err := safefs.New(root)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(fs, Options{MountPath: "/dav", DeleteRecursive: true, WriteEnabled: true, AllowCopy: true})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(ContextWithAccess(r.Context(), a)))
	}))
	t.Cleanup(srv.Close)
	return srv, fs
}

func do(t *testing.T, srv *httptest.Server, method, rawPath string, body string, hdr map[string]string) *http.Response {
	t.Helper()
	u, err := url.Parse(srv.URL + "/dav" + rawPath)
	if err != nil {
		t.Fatal(err)
	}
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, u.String(), rd)
	if err != nil {
		t.Fatal(err)
	}
	// 保留原始路径绕过 client 规范化（模拟攻击者）
	if strings.Contains(rawPath, "%") || strings.Contains(rawPath, "..") {
		req.URL.Opaque = u.Path
		// Opaque 需带完整转义原文
		req.URL.Opaque = rawPath
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, rawPath, err)
	}
	return resp
}

func TestReadOnlyAccess(t *testing.T) {
	srv, _ := newTestServerAccess(t, &Access{User: "ro", RW: false, AllRoot: true})
	if r := do(t, srv, "PUT", "/x.txt", "x", nil); r.StatusCode != http.StatusForbidden {
		t.Fatalf("只读用户 PUT 应 403，得 %d", r.StatusCode)
	}
	if r := do(t, srv, "MKCOL", "/d", "", nil); r.StatusCode != http.StatusForbidden {
		t.Fatalf("只读用户 MKCOL 应 403，得 %d", r.StatusCode)
	}
	if r := do(t, srv, "PROPFIND", "/", "", map[string]string{"Depth": "1"}); r.StatusCode != 207 {
		t.Fatalf("只读用户 PROPFIND 应 207，得 %d", r.StatusCode)
	}
}

func TestPutGetRoundtrip(t *testing.T) {
	srv, _ := newTestServer(t)
	if r := do(t, srv, "MKCOL", "/dir", "", nil); r.StatusCode != http.StatusCreated {
		t.Fatalf("MKCOL: %d", r.StatusCode)
	}
	r := do(t, srv, "PUT", "/dir/hello.txt", "hello world", nil)
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("PUT: %d", r.StatusCode)
	}
	r = do(t, srv, "GET", "/dir/hello.txt", "", nil)
	b, _ := io.ReadAll(r.Body)
	if r.StatusCode != 200 || string(b) != "hello world" {
		t.Fatalf("GET: %d %q", r.StatusCode, b)
	}
	// Range
	r = do(t, srv, "GET", "/dir/hello.txt", "", map[string]string{"Range": "bytes=6-"})
	b, _ = io.ReadAll(r.Body)
	if r.StatusCode != http.StatusPartialContent || string(b) != "world" {
		t.Fatalf("Range GET: %d %q", r.StatusCode, b)
	}
}

func TestPutNoParent(t *testing.T) {
	srv, _ := newTestServer(t)
	r := do(t, srv, "PUT", "/nodir/f.txt", "x", nil)
	if r.StatusCode != http.StatusConflict {
		t.Fatalf("期望 409，得到 %d", r.StatusCode)
	}
}

func TestPropfind(t *testing.T) {
	srv, _ := newTestServer(t)
	do(t, srv, "MKCOL", "/p", "", nil)
	do(t, srv, "PUT", "/p/a.txt", "12345", nil)
	r := do(t, srv, "PROPFIND", "/p", "", map[string]string{"Depth": "1"})
	if r.StatusCode != 207 {
		t.Fatalf("PROPFIND: %d", r.StatusCode)
	}
	b, _ := io.ReadAll(r.Body)
	x := string(b)
	for _, want := range []string{"multistatus", "a.txt", "getcontentlength", "collection"} {
		if !strings.Contains(x, want) {
			t.Fatalf("PROPFIND 响应缺少 %q:\n%s", want, x)
		}
	}
}

func TestMoveDelete(t *testing.T) {
	srv, _ := newTestServer(t)
	do(t, srv, "PUT", "/m.txt", "data", nil)
	r := do(t, srv, "MOVE", "/m.txt", "", map[string]string{"Destination": srv.URL + "/dav/m2.txt"})
	if r.StatusCode != http.StatusCreated {
		t.Fatalf("MOVE: %d", r.StatusCode)
	}
	if r := do(t, srv, "GET", "/m.txt", "", nil); r.StatusCode != http.StatusNotFound {
		t.Fatal("源文件应已消失")
	}
	if r := do(t, srv, "DELETE", "/m2.txt", "", nil); r.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE: %d", r.StatusCode)
	}
}

// 攻击面：原始 URL 逃逸必须全部被拦截（403/400/404/405，绝不能 200 泄出根外内容）。
func TestEscapeViaRawURL(t *testing.T) {
	srv, fs := newTestFS2(t)
	attacks := []string{
		"/%2e%2e/outside-secret.txt",
		"/..%2foutside-secret.txt",
		"/....//outside-secret.txt",
		"/a/../../outside-secret.txt",
		"/%252e%252e/outside-secret.txt",
		"/..\\outside-secret.txt",
	}
	for _, p := range attacks {
		resp := do(t, srv, "GET", p, "", nil)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if strings.Contains(string(b), "TOP-SECRET") {
			t.Fatalf("逃逸成功 %s -> %d %q", p, resp.StatusCode, b)
		}
	}
	_ = fs
}

// 在 TempDir 的父目录放一个秘密文件，尝试读它。
func newTestFS2(t *testing.T) (*httptest.Server, *safefs.FS) {
	t.Helper()
	base := t.TempDir()
	root := base + "/root"
	if err := mkDirAll(root); err != nil {
		t.Fatal(err)
	}
	if err := writeParentSecret(base); err != nil {
		t.Fatal(err)
	}
	fs, err := safefs.New(root)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHandler(fs, Options{MountPath: "/dav", DeleteRecursive: true, WriteEnabled: true})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, fs
}

func mkDirAll(p string) error { return os.MkdirAll(p, 0o755) }
func writeParentSecret(base string) error {
	return os.WriteFile(base+"/outside-secret.txt", []byte("TOP-SECRET"), 0o644)
}
