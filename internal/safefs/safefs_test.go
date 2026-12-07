package safefs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestFS(t *testing.T) (*FS, string) {
	t.Helper()
	root := t.TempDir()
	outside := filepath.Join(filepath.Dir(root), "outside-"+filepath.Base(root))
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("TOP-SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	fs, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	return fs, outside
}

// 逃逸攻击用例集：全部必须被拒绝（ErrEscape/ErrBadPath），绝不允许解析到根外。
func TestResolveEscape(t *testing.T) {
	fs, _ := newTestFS(t)
	cases := []string{
		"/..",
		"/../outside",
		"/a/../../outside",
		"/./../",
		"..%2f..%2fetc",
		"/%2e%2e/%2e%2e/windows/win.ini",
		"/..\\..\\windows",
		"\\..\\..\\windows",
		"/C:/Windows/win.ini",
		"C:\\Windows\\win.ini",
		"//server/share",
		"/\\\\server\\share",
		"/?/C:/x",
		"/a::b",
		"/%00/etc/passwd",
		"/....//....//etc/passwd",
		"/a/b/../../../../../../etc/passwd",
		"/%2E%2E%5c%2E%2E%5cwin.ini",
		"/con.txt",
		"/dir/nul",
		"/COM1",
		"/lpt9.log",
	}
	for _, p := range cases {
		abs, err := fs.Resolve(p)
		if err == nil {
			if !filepath.IsAbs(abs) {
				t.Fatalf("Resolve(%q) 返回相对路径: %q", p, abs)
			}
			clean := filepath.Clean(abs)
			if clean != filepath.Clean(fs.Root) && !isInside(fs.Root, clean) {
				t.Fatalf("Resolve(%q) 逃逸成功 -> %q", p, clean)
			}
		}
		if err != nil && !errors.Is(err, ErrEscape) && !errors.Is(err, ErrBadPath) {
			t.Fatalf("Resolve(%q) 返回意外错误: %v", p, err)
		}
	}
}

func isInside(root, target string) bool {
	sep := string(filepath.Separator)
	return len(target) > len(root) && target[:len(root)+1] == root+sep
}

// 正常路径必须可用。
func TestResolveNormal(t *testing.T) {
	fs, _ := newTestFS(t)
	for _, tc := range []struct{ in, wantSuffix string }{
		{"/a.txt", "a.txt"},
		{"/dir/sub/f.bin", filepath.Join("dir", "sub", "f.bin")},
		{"/", ""},
		{"/a/../b.txt", "b.txt"},
		{"/./x", filepath.Join("x")},
		{"/中文/文件 名.txt", filepath.Join("中文", "文件 名.txt")},
		{"/a//b", filepath.Join("a", "b")},
	} {
		abs, err := fs.Resolve(tc.in)
		if err != nil {
			t.Errorf("Resolve(%q) 意外失败: %v", tc.in, err)
			continue
		}
		if !isInside(fs.Root, filepath.Clean(abs)) && filepath.Clean(abs) != filepath.Clean(fs.Root) {
			t.Errorf("Resolve(%q)=%q 不在根内", tc.in, abs)
		}
	}
}

// 符号链接必须被拒绝（若操作系统支持创建）。
func TestSymlinkRejected(t *testing.T) {
	fs, outside := newTestFS(t)
	link := filepath.Join(fs.Root, "link.txt")
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), link); err != nil {
		t.Skipf("当前环境无法创建符号链接: %v", err)
	}
	if _, err := fs.Resolve("/link.txt"); !errors.Is(err, ErrSymlink) {
		t.Fatalf("符号链接未被拒绝: %v", err)
	}
	dirLink := filepath.Join(fs.Root, "dlink")
	if err := os.Symlink(outside, dirLink); err != nil {
		t.Skipf("无法创建目录符号链接: %v", err)
	}
	if _, err := fs.Resolve("/dlink/secret.txt"); !errors.Is(err, ErrSymlink) {
		t.Fatalf("目录符号链接逃逸未被拒绝: %v", err)
	}
}

func TestPutAtomic(t *testing.T) {
	fs, _ := newTestFS(t)
	abs, err := fs.Resolve("/x/y.txt")
	if err != nil {
		t.Fatal(err)
	}
	// 父目录不存在 -> ErrNoParent
	if _, err := fs.Put(abs, strings.NewReader("hi"), 0); !errors.Is(err, ErrNoParent) {
		t.Fatalf("期望 ErrNoParent，得到 %v", err)
	}
	if err := fs.MkdirAll(filepath.Dir(abs)); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Put(abs, strings.NewReader("hello"), 0); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(abs)
	if err != nil || string(data) != "hello" {
		t.Fatalf("写入内容不对: %q %v", data, err)
	}
	// 上限拦截
	if _, err := fs.Put(abs, strings.NewReader("0123456789"), 5); err == nil {
		t.Fatal("期望超过上限报错")
	}
	// 覆盖后无临时文件残留
	des, _ := os.ReadDir(filepath.Dir(abs))
	for _, d := range des {
		if len(d.Name()) >= 6 && d.Name()[:len(TempPrefix)] == TempPrefix {
			t.Fatalf("残留临时文件: %s", d.Name())
		}
	}
}

func TestRemovePolicy(t *testing.T) {
	fs, _ := newTestFS(t)
	dir, _ := fs.Resolve("/d")
	sub, _ := fs.Resolve("/d/a.txt")
	if err := fs.MkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	fs.Put(sub, strings.NewReader("1"), 0)
	if err := fs.Remove(dir, false); !errors.Is(err, ErrNotEmpty) {
		t.Fatalf("非空目录应拒绝非递归删除: %v", err)
	}
	if err := fs.Remove(dir, true); err != nil {
		t.Fatalf("递归删除失败: %v", err)
	}
}
