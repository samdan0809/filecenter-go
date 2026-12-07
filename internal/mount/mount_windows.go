//go:build windows

package mount

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// Options mount 子命令参数。
type Options struct {
	Server   string // http://host:port
	User     string // Basic 用户名，空 = filecenter
	Token    string
	Drive    string // 如 "Z:" 或 "Z"，空 = 自动
	Fix      bool
	Persist  bool
}

func (o Options) username() string {
	if o.User != "" {
		return o.User
	}
	return "filecenter"
}

const regKey = `HKLM\SYSTEM\CurrentControlSet\Services\WebClient\Parameters`

// davURL 中心 WebDAV 地址。
func davURL(server string) string {
	return strings.TrimSuffix(server, "/") + "/dav"
}

func run(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	out, err := cmd.CombinedOutput()
	s := strings.TrimSpace(string(out))
	// net/sc/reg 失败时把输出带出来便于诊断（含 GBK 转码兜底）
	if err != nil {
		return s, fmt.Errorf("%s: %w", decodeGBK(s), err)
	}
	return decodeGBK(s), nil
}

func decodeGBK(s string) string {
	// 粗略处理：GBK 中文错误信息在非 UTF-8 控制台会乱码，
	// 这里保留原文并附带可执行命令提示，不做完整转码。
	return s
}

// webClientRunning 检查 WebClient 服务状态。
func webClientRunning() (bool, error) {
	out, err := run("sc", "query", "WebClient")
	if err != nil {
		if strings.Contains(out, "1060") { // 服务不存在
			return false, nil
		}
		return false, err
	}
	return strings.Contains(out, "RUNNING"), nil
}

func regGetDWORD(name string) (uint32, bool, error) {
	out, err := run("reg", "query", regKey, "/v", name)
	if err != nil {
		if strings.Contains(out, "找不到") || strings.Contains(out, "ERROR") || strings.Contains(out, "cannot find") || strings.Contains(strings.ToLower(out), "not found") {
			return 0, false, nil
		}
		return 0, false, err
	}
	re := regexp.MustCompile(name + `\s+REG_DWORD\s+0x([0-9a-fA-F]+)`)
	m := re.FindStringSubmatch(out)
	if m == nil {
		return 0, false, nil
	}
	var v uint32
	fmt.Sscanf(m[1], "%x", &v)
	return v, true, nil
}

// Check 预检环境，返回问题清单；fix=true 时尝试修复（需管理员权限）。
func Check(o Options) error {
	if !strings.HasPrefix(o.Server, "http://") && !strings.HasPrefix(o.Server, "https://") {
		return fmt.Errorf("服务器地址需以 http:// 开头: %s", o.Server)
	}
	running, err := webClientRunning()
	if err != nil {
		return fmt.Errorf("检查 WebClient 服务失败: %w", err)
	}
	if !running {
		if !o.Fix {
			return fmt.Errorf("WebClient 服务未运行（WebDAV 映射依赖它）。\n手工命令：  sc config WebClient start= auto && net start WebClient\n或使用: filecenter mount --fix")
		}
		if _, err := run("sc", "config", "WebClient", "start=", "auto"); err != nil {
			return fmt.Errorf("设置 WebClient 自启失败（需管理员权限）: %w", err)
		}
		if _, err := run("net", "start", "WebClient"); err != nil {
			return fmt.Errorf("启动 WebClient 失败（需管理员权限）: %w", err)
		}
		fmt.Println("已启动 WebClient 服务")
	}
	// Basic 认证开关（非 HTTPS 端点必需）
	v, ok, err := regGetDWORD("UseBasicAuth")
	if err != nil {
		return err
	}
	if !ok || v != 1 {
		if !o.Fix {
			return fmt.Errorf("注册表 UseBasicAuth=%v（非 HTTPS 的 WebDAV 需要 =1）。\n手工命令：  reg add \"%s\" /v UseBasicAuth /t REG_DWORD /d 1 /f\n或使用: filecenter mount --fix", v, regKey)
		}
		if _, err := run("reg", "add", regKey, "/v", "UseBasicAuth", "/t", "REG_DWORD", "/d", "1", "/f"); err != nil {
			return fmt.Errorf("写注册表失败（需管理员权限）: %w", err)
		}
		restartWebClient()
		fmt.Println("已开启 UseBasicAuth 并重启 WebClient")
	}
	// 单文件大小上限（默认 50MB，放开到 4GB）
	limit, ok, err := regGetDWORD("FileSizeLimitInBytes")
	if err != nil {
		return err
	}
	if !ok || limit < 0xFFFFFFFF {
		if !o.Fix {
			return fmt.Errorf("WebClient 单文件上限 FileSizeLimitInBytes=%v（默认 50MB 太小）。\n手工命令：  reg add \"%s\" /v FileSizeLimitInBytes /t REG_DWORD /d 4294967295 /f\n或使用: filecenter mount --fix", limit, regKey)
		}
		if _, err := run("reg", "add", regKey, "/v", "FileSizeLimitInBytes", "/t", "REG_DWORD", "/d", "4294967295", "/f"); err != nil {
			return fmt.Errorf("写注册表失败（需管理员权限）: %w", err)
		}
		restartWebClient()
		fmt.Println("已放开单文件上限并重启 WebClient")
	}
	return nil
}

func restartWebClient() {
	_, _ = run("net", "stop", "WebClient")
	_, _ = run("net", "start", "WebClient")
}

// Mount 执行映射。
func Mount(o Options) error {
	if err := Check(o); err != nil {
		return err
	}
	drive, err := pickDrive(o.Drive, o.Server)
	if err != nil {
		return err
	}
	args := []string{"use", drive, davURL(o.Server), o.Token, "/user:" + o.username()}
	if o.Persist {
		args = append(args, "/persistent:yes")
	}
	if out, err := run("net", args...); err != nil {
		return fmt.Errorf("net use 失败: %v\n%s", err, out)
	}
	fmt.Printf("已映射 %s -> %s\n提示: 重负载/脚本场景优先用 filecenter push/pull（更快更稳）\n", drive, davURL(o.Server))
	_ = os.Getenv("WINDIR")
	return nil
}

// pickDrive 校验/挑选盘符。
func pickDrive(want, server string) (string, error) {
	used := map[string]bool{}
	// 逐盘符探测占用（net use <盘符> 能查到即已使用）
	for l := 'A'; l <= 'Z'; l++ {
		name := string(l) + ":"
		if _, err := run("net", "use", name); err == nil {
			used[name] = true // 盘符已被占用
		}
	}
	if want != "" {
		d := strings.ToUpper(want)
		if !strings.HasSuffix(d, ":") {
			d += ":"
		}
		if len(d) != 2 {
			return "", fmt.Errorf("非法盘符: %s", want)
		}
		if used[d] {
			return "", fmt.Errorf("盘符 %s 已被占用", d)
		}
		return d, nil
	}
	for l := 'Z'; l >= 'D'; l-- {
		d := string(l) + ":"
		if !used[d] {
			return d, nil
		}
	}
	return "", errors.New("没有空闲盘符")
}

// Unmount 卸载指定盘符；all=true 时卸载所有指向 WebDAV(/dav) 的映射。
func Unmount(drive string, all bool, server string) error {
	if !all {
		if drive == "" {
			return errors.New("请指定盘符，如 filecenter unmount Z:（或 --all）")
		}
		d := strings.ToUpper(drive)
		if !strings.HasSuffix(d, ":") {
			d += ":"
		}
		out, err := run("net", "use", d, "/delete", "/y")
		if err != nil {
			return fmt.Errorf("卸载 %s 失败: %v\n%s", d, err, out)
		}
		fmt.Printf("已卸载 %s\n", d)
		return nil
	}
	list, err := List()
	if err != nil {
		return err
	}
	n := 0
	for _, m := range list {
		if server != "" && !strings.HasPrefix(m.Remote, davURL(server)) {
			continue
		}
		if out, err := run("net", "use", m.Drive, "/delete", "/y"); err != nil {
			fmt.Fprintf(os.Stderr, "卸载 %s 失败: %v %s\n", m.Drive, err, out)
			continue
		}
		fmt.Printf("已卸载 %s -> %s\n", m.Drive, m.Remote)
		n++
	}
	if n == 0 {
		fmt.Println("没有本工具创建的映射需要卸载")
	}
	return nil
}

type Mapping struct {
	Drive  string
	Remote string
}

// List 列出当前 WebDAV 类型网络映射（远程路径以 http 开头）。
func List() ([]Mapping, error) {
	out, err := run("net", "use")
	if err != nil {
		return nil, err
	}
	var list []Mapping
	re := regexp.MustCompile(`(?m)^\s*([A-Za-z]:)\s+(https?://\S+)`)
	for _, m := range re.FindAllStringSubmatch(out, -1) {
		list = append(list, Mapping{Drive: strings.ToUpper(m[1]), Remote: m[2]})
	}
	return list, nil
}
