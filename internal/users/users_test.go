package users

import (
	"path/filepath"
	"testing"
)

func TestStoreBasics(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.yaml")
	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Upsert(&User{Name: "bob", Pass: "p123", RW: true, Roots: []string{"soft"}}); err != nil {
		t.Fatal(err)
	}
	if s.Check("bob", "p123") == nil {
		t.Fatal("正确密码应通过")
	}
	if s.Check("bob", "bad") != nil {
		t.Fatal("错误密码不应通过")
	}
	if s.Check("BOB", "p123") == nil {
		t.Fatal("用户名应大小写不敏感")
	}
	u := s.Check("bob", "p123")
	if !u.AllowsRoot("soft") || u.AllowsRoot("work") {
		t.Fatal("roots 白名单判定错误")
	}
	// 重新加载（模拟重启后热持久化）
	s2, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Check("bob", "p123") == nil {
		t.Fatal("重载后用户丢失")
	}
	// sha256 存储
	if err := s2.Upsert(&User{Name: "amy", Pass: HashPass("secret"), RW: false}); err != nil {
		t.Fatal(err)
	}
	if s2.Check("amy", "secret") == nil {
		t.Fatal("sha256 口令校验失败")
	}
	if s2.Check("amy", "SECRET") != nil {
		t.Fatal("sha256 错误口令不应通过")
	}
	if err := s2.Delete("amy"); err != nil {
		t.Fatal(err)
	}
	if s2.Check("amy", "secret") != nil {
		t.Fatal("删除后仍可登录")
	}
}

func TestStoreBadNames(t *testing.T) {
	path := filepath.Join(t.TempDir(), "users.yaml")
	s, _ := NewStore(path)
	for _, bad := range []string{"", "a b", `a/b`, "a..b", "con"} {
		if err := s.Upsert(&User{Name: bad, Pass: "x"}); err == nil {
			t.Fatalf("非法用户名应被拒绝: %q", bad)
		}
	}
}
