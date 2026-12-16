//go:build windows

package shellmenu

import (
	"fmt"
	"syscall"
	"unsafe"
)

// 直接调用 advapi32（syscall 标准库未导出 RegCreateKeyEx/RegDeleteKey），
// 避免依赖 golang.org/x/sys，也避开 reg.exe 对含引号命令行的转义坑。
var (
	modAdvapi32    = syscall.NewLazyDLL("advapi32.dll")
	procCreateKey  = modAdvapi32.NewProc("RegCreateKeyExW")
	procSetValue   = modAdvapi32.NewProc("RegSetValueExW")
	procDeleteKey  = modAdvapi32.NewProc("RegDeleteKeyW")
	procMessageBox = syscall.NewLazyDLL("user32.dll").NewProc("MessageBoxW")
)

const menuKey = `filecenter`

// 文件右键与文件夹右键都要注册。
var subKeys = []string{
	`Software\Classes\*\shell\` + menuKey,
	`Software\Classes\Directory\shell\` + menuKey,
}

func rootKey(system bool) (syscall.Handle, string, uint32) {
	if system {
		return syscall.Handle(syscall.HKEY_LOCAL_MACHINE), "HKLM", syscall.KEY_WRITE | syscall.KEY_WOW64_64KEY
	}
	return syscall.Handle(syscall.HKEY_CURRENT_USER), "HKCU", syscall.KEY_WRITE | syscall.KEY_WOW64_64KEY
}

func utf16p(s string) (*uint16, error) {
	u, err := syscall.UTF16FromString(s)
	if err != nil {
		return nil, err
	}
	return &u[0], nil
}

func createKey(root syscall.Handle, sub string, sam uint32) (syscall.Handle, error) {
	p, err := utf16p(sub)
	if err != nil {
		return 0, err
	}
	var h syscall.Handle
	var disposition uint32
	r, _, _ := syscall.Syscall9(procCreateKey.Addr(), 9,
		uintptr(root), uintptr(unsafe.Pointer(p)), 0, 0, 0,
		uintptr(sam), 0,
		uintptr(unsafe.Pointer(&h)), uintptr(unsafe.Pointer(&disposition)))
	if r != 0 {
		return 0, fmt.Errorf("创建注册表键 %s 失败: %w", sub, syscall.Errno(r))
	}
	return h, nil
}

func setString(h syscall.Handle, name, value string) error {
	np, err := utf16p(name)
	if err != nil {
		return err
	}
	v, err := syscall.UTF16FromString(value)
	if err != nil {
		return err
	}
	r, _, _ := syscall.Syscall6(procSetValue.Addr(), 6,
		uintptr(h), uintptr(unsafe.Pointer(np)), 0, uintptr(syscall.REG_SZ),
		uintptr(unsafe.Pointer(&v[0])), uintptr(len(v)*2))
	if r != 0 {
		return fmt.Errorf("写注册表值 %q 失败: %w", name, syscall.Errno(r))
	}
	return nil
}

func deleteKey(root syscall.Handle, sub string) error {
	p, err := utf16p(sub)
	if err != nil {
		return err
	}
	r, _, _ := syscall.Syscall(procDeleteKey.Addr(), 2,
		uintptr(root), uintptr(unsafe.Pointer(p)), 0)
	// 未注册过视为成功（ERROR_FILE_NOT_FOUND=2）。
	if r != 0 && r != uintptr(syscall.ERROR_FILE_NOT_FOUND) {
		return fmt.Errorf("删除注册表键 %s 失败: %w", sub, syscall.Errno(r))
	}
	return nil
}

// Install 注册右键菜单。默认写 HKCU（当前用户，无需管理员）；--system 写 HKLM。
func Install(o Options) error {
	root, _, sam := rootKey(o.System)
	cmd := o.CommandLine()
	for _, sub := range subKeys {
		h, err := createKey(root, sub, sam)
		if err != nil {
			return err
		}
		// 菜单显示文字
		if err := setString(h, "", MenuTitle); err != nil {
			syscall.RegCloseKey(h)
			return err
		}
		// 菜单图标用 exe 自带图标
		_ = setString(h, "Icon", quoteArg(o.Exe)+",0")
		syscall.RegCloseKey(h)

		ch, err := createKey(root, sub+`\command`, sam)
		if err != nil {
			return err
		}
		if err := setString(ch, "", cmd); err != nil {
			syscall.RegCloseKey(ch)
			return err
		}
		syscall.RegCloseKey(ch)
	}
	return nil
}

// Uninstall 删除右键菜单；未注册时静默成功。
func Uninstall(o Options) error {
	root, _, _ := rootKey(o.System)
	for _, sub := range subKeys {
		if err := deleteKey(root, sub+`\command`); err != nil {
			return err
		}
		if err := deleteKey(root, sub); err != nil {
			return err
		}
	}
	return nil
}

// Status 打印当前注册状态与菜单命令。
func Status(o Options) error {
	root, label, _ := rootKey(o.System)
	found := 0
	for _, sub := range subKeys {
		p, err := utf16p(sub + `\command`)
		if err != nil {
			return err
		}
		var h syscall.Handle
		if err := syscall.RegOpenKeyEx(root, p, 0, syscall.KEY_READ|syscall.KEY_WOW64_64KEY, &h); err != nil {
			continue // 该位置未注册
		}
		cmd, ok, err := queryString(h, "")
		syscall.RegCloseKey(h)
		if err != nil {
			return err
		}
		if ok {
			found++
			fmt.Printf("已注册 [%s\\%s]\n  %s\n", label, sub, cmd)
		}
	}
	if found == 0 {
		fmt.Printf("未注册右键菜单（%s 范围）\n", label)
	}
	return nil
}

func queryString(h syscall.Handle, name string) (string, bool, error) {
	np, err := utf16p(name)
	if err != nil {
		return "", false, err
	}
	var typ uint32
	var size uint32
	if err := syscall.RegQueryValueEx(h, np, nil, &typ, nil, &size); err != nil {
		if err == syscall.ERROR_FILE_NOT_FOUND {
			return "", false, nil
		}
		return "", false, err
	}
	if size == 0 {
		return "", true, nil
	}
	buf := make([]byte, size)
	if err := syscall.RegQueryValueEx(h, np, nil, &typ, &buf[0], &size); err != nil {
		return "", false, err
	}
	u := unsafe.Slice((*uint16)(unsafe.Pointer(&buf[0])), size/2)
	return syscall.UTF16ToString(u), true, nil
}

// Alert 在右键菜单发起的上传失败时弹窗提示（命令行直接调用不会带 --alert）。
func Alert(title, msg string) {
	t, err := utf16p(title)
	if err != nil {
		return
	}
	m, err := utf16p(msg)
	if err != nil {
		return
	}
	// MB_ICONERROR(0x10) | MB_SETFOREGROUND(0x10000)
	syscall.Syscall6(procMessageBox.Addr(), 4, 0,
		uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), uintptr(0x10|0x10000), 0, 0)
}
