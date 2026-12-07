// Package users 管理服务端用户库：目录级白名单 + 读/写权限。
// 存储为扁平 users.yaml（WebUI 可热编辑回写），密码支持明文与 sha256:<hex>。
package users

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"filecenter/internal/config"
)

type User struct {
	Name  string
	Pass  string   // 明文，或 "sha256:<hex>"
	RW    bool
	Roots []string // 允许的共享目录别名；空 = 全部
}

// AllRoot 是否可访问全部共享目录。
func (u *User) AllRoot() bool { return len(u.Roots) == 0 }

// AllowsRoot 判断别名是否在白名单内。
func (u *User) AllowsRoot(alias string) bool {
	if u.AllRoot() {
		return true
	}
	for _, r := range u.Roots {
		if strings.EqualFold(r, alias) {
			return true
		}
	}
	return false
}

type Store struct {
	mu   sync.RWMutex
	path string
	list map[string]*User // key: 小写名
}

func NewStore(path string) (*Store, error) {
	s := &Store{path: path, list: map[string]*User{}}
	if path == "" {
		return s, nil
	}
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return s, nil // 首次使用：空库
		}
		return nil, err
	}
	kvs, err := config.ParseKV(path)
	if err != nil {
		return nil, fmt.Errorf("解析用户库失败: %w", err)
	}
	for _, kv := range kvs {
		if !strings.HasPrefix(kv.Key, "user.") {
			return nil, fmt.Errorf("用户库 %s: 期望 user.<名>.pass/.rw/.roots", kv.Key)
		}
		parts := strings.SplitN(strings.TrimPrefix(kv.Key, "user."), ".", 2)
		if len(parts) != 2 {
			return nil, fmt.Errorf("用户库 %s: 期望 user.<名>.pass/.rw/.roots", kv.Key)
		}
		name, field := parts[0], parts[1]
		u, ok := s.list[strings.ToLower(name)]
		if !ok {
			u = &User{Name: name}
			s.list[strings.ToLower(name)] = u
		}
		switch field {
		case "pass":
			u.Pass = kv.Value
		case "rw":
			u.RW = strings.EqualFold(kv.Value, "true") || kv.Value == "1" || strings.EqualFold(kv.Value, "yes")
		case "roots":
			for _, r := range strings.Split(kv.Value, ",") {
				if r = strings.TrimSpace(r); r != "" {
					u.Roots = append(u.Roots, r)
				}
			}
		default:
			return nil, fmt.Errorf("用户库未知字段 %q", field)
		}
	}
	for _, u := range s.list {
		if u.Pass == "" {
			return nil, fmt.Errorf("用户 %s 缺少 pass", u.Name)
		}
	}
	return s, nil
}

// Check 按用户名+密码验证，成功返回用户。恒定时间比较。
func (s *Store) Check(name, pass string) *User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	u, ok := s.list[strings.ToLower(name)]
	if !ok || u.Pass == "" {
		return nil
	}
	if match(u.Pass, pass) {
		return u
	}
	return nil
}

func match(stored, input string) bool {
	if strings.HasPrefix(strings.ToLower(stored), "sha256:") {
		sum := sha256.Sum256([]byte(input))
		want, err := hex.DecodeString(stored[7:])
		if err != nil {
			return false
		}
		return subtle.ConstantTimeCompare(sum[:], want) == 1
	}
	return subtle.ConstantTimeCompare([]byte(stored), []byte(input)) == 1
}

// HashPass 生成可存储的哈希形式（WebUI 改密码时可选用）。
func HashPass(pass string) string {
	sum := sha256.Sum256([]byte(pass))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// List 按名称排序返回副本。
func (s *Store) List() []*User {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*User, 0, len(s.list))
	for _, u := range s.list {
		cp := *u
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Upsert 新增或更新用户并落盘。
func (s *Store) Upsert(u *User) error {
	if err := checkName(u.Name); err != nil {
		return err
	}
	if u.Pass == "" {
		return fmt.Errorf("密码不能为空")
	}
	s.mu.Lock()
	s.list[strings.ToLower(u.Name)] = u
	s.mu.Unlock()
	return s.Save()
}

// Delete 删除用户并落盘。
func (s *Store) Delete(name string) error {
	s.mu.Lock()
	if _, ok := s.list[strings.ToLower(name)]; !ok {
		s.mu.Unlock()
		return fmt.Errorf("用户 %s 不存在", name)
	}
	delete(s.list, strings.ToLower(name))
	s.mu.Unlock()
	return s.Save()
}

func checkName(name string) error {
	if name == "" || len(name) > 32 || strings.ContainsAny(name, `/\:*?"<>| .`) || config.IsReservedNameLike(name) {
		return fmt.Errorf("非法用户名: %q（1-32 位，不含空格、点与特殊字符，非系统保留名）", name)
	}
	return nil
}

// Save 全量写回 users 文件（原子替换）。
func (s *Store) Save() error {
	if s.path == "" {
		return fmt.Errorf("未配置 users_file")
	}
	var b strings.Builder
	b.WriteString("# filecenter 用户库（WebUI 管理，自动维护）\n")
	b.WriteString("# pass 支持明文或 sha256:<hex>；roots 逗号分隔的共享目录别名，空 = 全部\n")
	for _, u := range s.List() {
		fmt.Fprintf(&b, "user.%s.pass: %q\n", u.Name, u.Pass)
		fmt.Fprintf(&b, "user.%s.rw: %t\n", u.Name, u.RW)
		fmt.Fprintf(&b, "user.%s.roots: %q\n", u.Name, strings.Join(u.Roots, ","))
	}
	tmp := s.path + ".saving"
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	if _, err := os.Stat(s.path); err == nil {
		os.Remove(s.path)
	}
	return os.Rename(tmp, s.path)
}
