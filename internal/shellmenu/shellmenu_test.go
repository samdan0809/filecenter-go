package shellmenu

import (
	"reflect"
	"testing"
)

func TestQuoteArg(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", `""`},
		{"plain", "plain"},
		{"a b", `"a b"`},
		{`C:\dir\`, `C:\dir\`},
		{`C:\my dir\`, `"C:\my dir\\"`},
		{`a"b`, `"a\"b"`},
		{`C:\dir\"x`, `"C:\dir\\\"x"`},
	}
	for _, c := range cases {
		if got := quoteArg(c.in); got != c.want {
			t.Errorf("quoteArg(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestConnArgs(t *testing.T) {
	site := Options{Site: "main", Server: "http://ignored", Token: "ignored"}
	if got, want := site.ConnArgs(), []string{"-s", "main"}; !reflect.DeepEqual(got, want) {
		t.Errorf("站点参数 = %v, want %v", got, want)
	}
	direct := Options{Server: "http://192.168.1.10:6266", User: "zhangsan", Token: "secret"}
	want := []string{"--server", "http://192.168.1.10:6266", "--user", "zhangsan", "--token", "secret"}
	if got := direct.ConnArgs(); !reflect.DeepEqual(got, want) {
		t.Errorf("显式连接参数 = %v, want %v", got, want)
	}
	admin := Options{Server: "http://x:1", Token: "t"}
	if got := admin.ConnArgs(); !reflect.DeepEqual(got, []string{"--server", "http://x:1", "--token", "t"}) {
		t.Errorf("管理员参数 = %v", got)
	}
}

func TestCommandLine(t *testing.T) {
	o := Options{
		Exe:    `C:\Program Files\filecenter\filecenter.exe`,
		Site:   "main",
		Remote: "/upload",
	}
	want := `"C:\Program Files\filecenter\filecenter.exe" __send --alert -s main --remote /upload "%1"`
	if got := o.CommandLine(); got != want {
		t.Errorf("CommandLine() = %q, want %q", got, want)
	}

	o2 := Options{Exe: `D:\fc.exe`, Server: "http://192.168.1.10:6266", Token: "tok", Remote: "/共享/收件箱"}
	want2 := `D:\fc.exe __send --alert --server http://192.168.1.10:6266 --token tok --remote /共享/收件箱 "%1"`
	if got := o2.CommandLine(); got != want2 {
		t.Errorf("CommandLine() = %q, want %q", got, want2)
	}
}

func TestNormalizeRemote(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", "/"},
		{"/", "/"},
		{"/upload/", "/upload"},
		{`/共享\收件箱/`, "/共享/收件箱"},
	}
	for _, c := range cases {
		if got := normalizeRemote(c.in); got != c.want {
			t.Errorf("normalizeRemote(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestTargetPath(t *testing.T) {
	cases := []struct{ remote, local, want string }{
		{"/upload", `C:\Users\me\报告.docx`, "/upload/报告.docx"},
		{"/upload/", `/home/me/photo.jpg`, "/upload/photo.jpg"},
		{"/", `C:\data`, "/data"},
		{"", `folder`, "/folder"},
		{`/共享\收件箱`, `D:\项目\源码`, "/共享/收件箱/源码"},
	}
	for _, c := range cases {
		if got := TargetPath(c.remote, c.local); got != c.want {
			t.Errorf("TargetPath(%q, %q) = %q, want %q", c.remote, c.local, got, c.want)
		}
	}
}

func TestRemoteOK(t *testing.T) {
	if err := RemoteOK("/upload"); err != nil {
		t.Errorf("合法路径被拒: %v", err)
	}
	if err := RemoteOK("upload"); err == nil {
		t.Error("相对路径应被拒绝")
	}
}
