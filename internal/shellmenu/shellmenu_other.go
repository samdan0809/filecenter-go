//go:build !windows

package shellmenu

import "fmt"

// 右键菜单依赖 Windows 资源管理器注册表，其他平台给出说明而不报错。
func Install(o Options) error {
	fmt.Printf("右键菜单注册仅支持 Windows。\n在其他平台可用 filecenter push/pull 或 filecenter mount。\n")
	return nil
}

func Uninstall(o Options) error {
	fmt.Println("非 Windows 平台无需注销右键菜单。")
	return nil
}

func Status(o Options) error {
	fmt.Println("右键菜单仅支持 Windows；当前平台未注册。")
	return nil
}

func Alert(title, msg string) {}
