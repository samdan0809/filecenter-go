// Package config 加载 filecenter 配置（服务端 config.yaml/toml，客户端 client.yaml/toml）。
// 扁平 key/value 零依赖解析，支持点号键（site.x.server、root.x）：
//   - .toml（默认）：key = value
//   - .yaml / .yml：key: value
package config

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ---------- 服务端 ----------

// RootSpec 一个共享目录：别名（Web 路径首段）+ 磁盘路径。
type RootSpec struct {
	Alias string
	Path  string // 已校验的绝对真实路径
}

type Config struct {
	Listen          string
	Root            string // 单根模式
	Roots           []RootSpec
	Token           string
	UsersFile       string // 用户库（WebUI 管理，默认与配置文件同目录 users.yaml）
	LogFile         string
	DeleteRecursive bool
	AllowCopy       bool
	MaxUploadSize   int64
	ClientWrite     bool
}

func (c *Config) Multi() bool { return len(c.Roots) > 0 }

// RootDesc 供日志/状态展示。
func (c *Config) RootDesc() string {
	if !c.Multi() {
		return c.Root
	}
	names := make([]string, 0, len(c.Roots))
	for _, r := range c.Roots {
		names = append(names, "/"+r.Alias)
	}
	return strings.Join(names, " ")
}

func Default() *Config {
	return &Config{
		Listen:          ":8080",
		DeleteRecursive: true,
		ClientWrite:     true,
	}
}

// Load 读取服务端配置；环境变量 FILECENTER_TOKEN 优先于文件。
func Load(path string) (*Config, error) {
	kvs, err := parseFlat(path)
	if err != nil {
		return nil, err
	}
	cfg := Default()
	seen := map[string]bool{}
	rootAlias := map[string]int{}
	for _, kv := range kvs {
		k, v, lineNo := kv.k, kv.v, kv.line
		if err := cfg.apply(k, v, seen, rootAlias); err != nil {
			return nil, fmt.Errorf("配置第 %d 行: %w", lineNo, err)
		}
	}
	return cfg, cfg.Validate()
}

func (cfg *Config) apply(k, v string, seen map[string]bool, rootAlias map[string]int) error {
	var err error
	if strings.HasPrefix(k, "root.") {
		alias := strings.TrimSpace(strings.TrimPrefix(k, "root."))
		if err := checkAlias(alias); err != nil {
			return err
		}
		if _, dup := rootAlias[alias]; dup {
			return fmt.Errorf("共享目录别名重复: %s", alias)
		}
		abs, err := filepath.Abs(v)
		if err != nil {
			return err
		}
		if rp, e := filepath.EvalSymlinks(abs); e == nil {
			abs = rp
		}
		rootAlias[alias] = len(cfg.Roots)
		cfg.Roots = append(cfg.Roots, RootSpec{Alias: alias, Path: filepath.Clean(abs)})
		return nil
	}
	seen[k] = true
	switch k {
	case "listen":
		cfg.Listen = v
	case "root":
		cfg.Root = v
	case "token":
		cfg.Token = v
	case "users_file":
		cfg.UsersFile = v
	case "log_file":
		cfg.LogFile = v
	case "delete_recursive":
		cfg.DeleteRecursive, err = strconv.ParseBool(v)
	case "allow_copy":
		cfg.AllowCopy, err = strconv.ParseBool(v)
	case "max_upload_size":
		cfg.MaxUploadSize, err = strconv.ParseInt(v, 10, 64)
	case "client_write":
		cfg.ClientWrite, err = strconv.ParseBool(v)
	default:
		err = fmt.Errorf("未知配置项 %q", k)
	}
	return err
}

func checkAlias(alias string) error {
	if alias == "" || alias == "." || alias == ".." ||
		strings.ContainsAny(alias, `/\:*?"<>|`) || isReservedNameLike(alias) {
		return fmt.Errorf("非法共享目录别名: %q", alias)
	}
	return nil
}

// IsReservedNameLike 判断 Windows 保留设备名（供用户/别名等命名校验复用）。
func IsReservedNameLike(name string) bool { return isReservedNameLike(name) }

func isReservedNameLike(name string) bool {
	base := strings.ToLower(name)
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	switch base {
	case "con", "prn", "aux", "nul":
		return true
	}
	if (strings.HasPrefix(base, "com") || strings.HasPrefix(base, "lpt")) && len(base) == 4 {
		return base[3] >= '1' && base[3] <= '9'
	}
	return false
}

func (c *Config) Validate() error {
	if c.Listen == "" {
		return fmt.Errorf("listen 不能为空")
	}
	if c.Multi() {
		if c.Root != "" {
			return fmt.Errorf("root 与 root.<别名> 不能同时配置")
		}
		for _, r := range c.Roots {
			if err := validateDir(r.Path); err != nil {
				return fmt.Errorf("共享目录 %s: %w", r.Alias, err)
			}
		}
	} else {
		if c.Root == "" {
			return fmt.Errorf("root 未配置：共享根目录是必填项（或用 root.<别名> 配置多个）")
		}
		if err := validateDir(c.Root); err != nil {
			return err
		}
		if rp, err := filepath.EvalSymlinks(c.Root); err == nil {
			c.Root = rp
		}
	}
	if c.Token == "" {
		return fmt.Errorf("token 未配置：请设置口令，或用环境变量 FILECENTER_TOKEN 注入")
	}
	if c.MaxUploadSize < 0 {
		return fmt.Errorf("max_upload_size 不能为负")
	}
	return nil
}

func validateDir(abs string) error {
	// 拒绝盘符根与文件系统根，避免整盘共享
	vol := filepath.VolumeName(abs)
	if filepath.Clean(abs) == vol+string(filepath.Separator) || filepath.Clean(abs) == string(filepath.Separator) {
		return fmt.Errorf("不能是盘符或文件系统根目录: %s", abs)
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return fmt.Errorf("目录不存在: %s（请先创建，或检查配置）", abs)
	}
	if !fi.IsDir() {
		return fmt.Errorf("不是目录: %s", abs)
	}
	return nil
}

// ApplyEnv 环境变量覆盖口令。
func (c *Config) ApplyEnv() {
	if v := os.Getenv("FILECENTER_TOKEN"); v != "" {
		c.Token = v
	}
}

// ---------- 客户端 ----------

// Site 一个中心节点站点。
type Site struct {
	Name   string
	Server string
	User   string // WebDAV/Basic 用户名；空 = 口令即管理员 token
	Token  string
}

// ClientConfig client.yaml：default_site + site.<名>.server/.token。
type ClientConfig struct {
	DefaultSite string
	Sites       []Site
}

func (cc *ClientConfig) Find(name string) (*Site, bool) {
	for i := range cc.Sites {
		if strings.EqualFold(cc.Sites[i].Name, name) {
			return &cc.Sites[i], true
		}
	}
	return nil, false
}

// LoadClient 读取客户端配置文件。
func LoadClient(path string) (*ClientConfig, error) {
	kvs, err := parseFlat(path)
	if err != nil {
		return nil, err
	}
	cc := &ClientConfig{}
	type sv struct {
		server, user, token string
	}
	sites := map[string]*sv{}
	var order []string
	for _, kv := range kvs {
		k, v, lineNo := kv.k, kv.v, kv.line
		switch {
		case k == "default_site":
			cc.DefaultSite = v
		case strings.HasPrefix(k, "site."):
			rest := strings.TrimPrefix(k, "site.")
			parts := strings.SplitN(rest, ".", 2)
			if len(parts) != 2 || (parts[1] != "server" && parts[1] != "token" && parts[1] != "user") {
				return nil, fmt.Errorf("配置第 %d 行: 期望 site.<名>.server/.user/.token", lineNo)
			}
			name := strings.TrimSpace(parts[0])
			if name == "" {
				return nil, fmt.Errorf("配置第 %d 行: 站点名为空", lineNo)
			}
			s, ok := sites[name]
			if !ok {
				s = &sv{}
				sites[name] = s
				order = append(order, name)
			}
			switch parts[1] {
			case "server":
				s.server = v
			case "user":
				s.user = v
			case "token":
				s.token = v
			}
		default:
			return nil, fmt.Errorf("配置第 %d 行: 未知配置项 %q", lineNo, k)
		}
	}
	for _, n := range order {
		if sites[n].server == "" {
			return nil, fmt.Errorf("站点 %s 缺少 server", n)
		}
		cc.Sites = append(cc.Sites, Site{Name: n, Server: sites[n].server, User: sites[n].user, Token: sites[n].token})
	}
	if cc.DefaultSite != "" {
		if _, ok := cc.Find(cc.DefaultSite); !ok {
			return nil, fmt.Errorf("default_site %q 不存在", cc.DefaultSite)
		}
	}
	return cc, nil
}

// FindClientConfig 查找客户端配置：当前目录 client.yaml|toml → 可执行文件所在目录（全局）。
// 找不到返回空（不算错误）。
func FindClientConfig() *ClientConfig {
	candidates := []string{"client.yaml", "client.toml"}
	var dirs []string
	if wd, err := os.Getwd(); err == nil {
		dirs = append(dirs, wd)
	}
	if exe, err := os.Executable(); err == nil {
		if ed := filepath.Dir(exe); len(dirs) == 0 || ed != dirs[0] {
			dirs = append(dirs, ed)
		}
	}
	for _, d := range dirs {
		for _, name := range candidates {
			p := filepath.Join(d, name)
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				if cc, err := LoadClient(p); err == nil && len(cc.Sites) > 0 {
					return cc
				}
			}
		}
	}
	return nil
}

// ---------- 公共解析 ----------

type kvPair struct {
	k, v string
	line int
}

// KV 对外暴露的扁平键值对。
type KV struct {
	Key, Value string
}

// ParseKV 导出给其他包（如 users）复用的扁平配置解析。
func ParseKV(path string) ([]KV, error) {
	kvs, err := parseFlat(path)
	if err != nil {
		return nil, err
	}
	out := make([]KV, 0, len(kvs))
	for _, p := range kvs {
		out = append(out, KV{Key: p.k, Value: p.v})
	}
	return out, nil
}

// parseFlat 解析扁平配置文件（分隔符按扩展名：yaml 用 :，其余用 =）。
func parseFlat(path string) ([]kvPair, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("打开配置文件失败: %w", err)
	}
	defer f.Close()

	sep := "="
	switch strings.ToLower(filepath.Ext(path)) {
	case ".yaml", ".yml":
		sep = ":"
	}

	var out []kvPair
	sc := bufio.NewScanner(f)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "[") {
			continue
		}
		k, v, ok := strings.Cut(line, sep)
		if !ok {
			return nil, fmt.Errorf("配置第 %d 行不是 key %s value 形式", lineNo, sep)
		}
		k = strings.TrimSpace(k)
		v = stripComment(strings.TrimSpace(v))
		v = strings.Trim(v, "\"'")
		out = append(out, kvPair{k: k, v: v, line: lineNo})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func stripComment(v string) string {
	// 只在引号外去注释
	if strings.HasPrefix(v, "\"") || strings.HasPrefix(v, "'") {
		q := v[:1]
		if end := strings.Index(v[1:], q); end >= 0 {
			return v[:1+end+1]
		}
		return v
	}
	if i := strings.Index(v, "#"); i >= 0 {
		v = strings.TrimSpace(v[:i])
	}
	return v
}
