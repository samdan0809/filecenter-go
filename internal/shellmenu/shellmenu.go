// Package shellmenu 管理资源管理器右键菜单“发送到filecenter服务端”。
// 菜单项写入注册表，实际调用本 exe 的隐藏子命令 __send 完成上传。
// 纯标准库，无第三方依赖。
package shellmenu

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"filecenter/internal/client"
)

const (
	// MenuTitle 右键菜单显示文字。
	MenuTitle = "发送到filecenter服务端"
	// SendVerb 隐藏子命令名，菜单项实际调用它。
	SendVerb = "__send"
	// DefaultRemote 默认上传目标目录。
	DefaultRemote = "/upload"
)

// Options 描述要写入注册表的菜单项。
type Options struct {
	Exe    string // filecenter.exe 绝对路径
	Site   string // 站点名；非空时菜单只保存站点名，凭据留在 client.yaml
	Server string // 站点名为空时使用的连接参数
	User   string
	Token  string
	Remote string // 远端目标目录，如 /upload
	System bool   // true=HKLM(所有用户,需管理员)，false=HKCU(当前用户)
}

// ConnArgs 返回 __send 使用的连接参数。
func (o Options) ConnArgs() []string {
	if o.Site != "" {
		return []string{"-s", o.Site}
	}
	args := []string{"--server", o.Server}
	if o.User != "" {
		args = append(args, "--user", o.User)
	}
	if o.Token != "" {
		args = append(args, "--token", o.Token)
	}
	return args
}

// CommandLine 生成注册表 command 键的默认值。
// %1 由资源管理器替换为选中项；多选时其余项由资源管理器追加为后续参数。
func (o Options) CommandLine() string {
	parts := []string{quoteArg(o.Exe), SendVerb, "--alert"}
	parts = append(parts, o.ConnArgs()...)
	parts = append(parts, "--remote", quoteArg(o.Remote), `"%1"`)
	return strings.Join(parts, " ")
}

// normalizeRemote 归一化远端目录：统一分隔符、去掉尾斜杠，根保留 "/" 。
func normalizeRemote(remote string) string {
	r := strings.TrimRight(strings.ReplaceAll(remote, "\\", "/"), "/")
	if r == "" {
		return "/"
	}
	return r
}

// TargetPath 计算一个本地项上传后的远端完整路径：<remote>/<本地名称>。
func TargetPath(remote, local string) string {
	remote = normalizeRemote(remote)
	// 统一按 "/" 取末段，兼容 Windows 路径与非 Windows 上的测试。
	cleaned := strings.TrimRight(strings.ReplaceAll(local, "\\", "/"), "/")
	base := cleaned[strings.LastIndex(cleaned, "/")+1:]
	if base == "" || base == "." {
		base = "item"
	}
	if remote == "/" {
		return "/" + base
	}
	return remote + "/" + base
}

// Send 把选中的一个或多个本地项上传到 remote 下（保留原名称）。
// 先逐级创建目标目录（已存在则复用），避免服务端报“父目录不存在”。
// 目录自动递归上传；单项失败不阻断其余项，最后汇总错误。
func Send(c *client.Client, locals []string, remote string) error {
	if len(locals) == 0 {
		return fmt.Errorf("没有待发送的文件或文件夹")
	}
	remote = normalizeRemote(remote)
	if err := c.Mkdir(remote, true); err != nil {
		// Mkcol 把 405(已存在)视为成功；这里剩下的都是权限/路径等真错误。
		return fmt.Errorf("准备上传目录 %s 失败: %w", remote, err)
	}
	var errs []string
	for _, local := range locals {
		target := TargetPath(remote, local)
		if err := c.Push(client.PushOptions{Local: local, Remote: target, Rec: true}); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", local, err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%d 项发送失败:\n%s", len(errs), strings.Join(errs, "\n"))
	}
	return nil
}

// RemoteOK 校验上传目标目录写法。
func RemoteOK(remote string) error {
	if !strings.HasPrefix(remote, "/") {
		return fmt.Errorf("目标目录必须是远端路径（以 / 开头）: %s", remote)
	}
	return nil
}

// ExePath 返回当前可执行文件的绝对路径。
func ExePath() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Abs(p)
}

// quoteArg 按 Windows CreateProcess 规则转义单个参数（与 syscall.EscapeArg 一致）。
func quoteArg(s string) string {
	if s == "" {
		return `""`
	}
	if !strings.ContainsAny(s, " \t\"") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); {
		if s[i] == '\\' {
			j := i
			for j < len(s) && s[j] == '\\' {
				j++
			}
			n := j - i
			switch {
			case j < len(s) && s[j] == '"':
				b.WriteString(strings.Repeat("\\", n*2+1))
				b.WriteByte('"')
				j++
			case j == len(s):
				// 结尾的反斜杠在闭引号前必须加倍，否则会转义引号
				b.WriteString(strings.Repeat("\\", n*2))
			default:
				b.WriteString(strings.Repeat("\\", n))
			}
			i = j
			continue
		}
		if s[i] == '"' {
			b.WriteString(`\"`)
			i++
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	b.WriteByte('"')
	return b.String()
}
