//go:build !windows

package mount

import "fmt"

type Options struct {
	Server  string
	User    string
	Token   string
	Drive   string
	Fix     bool
	Persist bool
}

// Mount 非 Windows 平台不封装系统挂载，给出 rclone/davfs2 指引。
func Mount(o Options) error {
	fmt.Printf(`非 Windows 平台请使用以下方式挂载 %s：

  rclone 方式（推荐）:
    rclone config create filecenter webdav url=%s/dav vendor=other user=filecenter
    # 口令交互输入，或 RCLONE_CONFIG_FILECENTER_PASS=<口令>
    rclone mount filecenter: ~/mnt/filecenter --daemon

  Linux 内核 davfs2 方式:
    sudo apt install davfs2
    sudo mount -t davfs %s/dav /mnt/filecenter -o username=filecenter

  macOS: 访达 -> 前往 -> 连接服务器 -> %s/dav
`, o.Server, trim(o.Server), trim(o.Server), trim(o.Server))
	return nil
}

func Unmount(drive string, all bool, server string) error {
	fmt.Println("非 Windows 平台请自行卸载：rclone umount ~/mnt/filecenter / sudo umount /mnt/filecenter")
	return nil
}

type Mapping struct {
	Drive  string
	Remote string
}

func List() ([]Mapping, error) { return nil, nil }

func trim(s string) string {
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}
