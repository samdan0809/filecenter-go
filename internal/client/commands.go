package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// PushOptions push 子命令参数。
type PushOptions struct {
	Local   string // 本地路径，"-" 表示 stdin
	Remote  string // 中心内路径
	Rec     bool
	Force   bool
	Quiet   bool
}

func (c *Client) Push(o PushOptions) error {
	if !strings.HasPrefix(o.Remote, "/") {
		return fmt.Errorf("远端路径必须以 / 开头: %s", o.Remote)
	}
	if o.Local == "-" {
		if strings.HasSuffix(o.Remote, "/") {
			return errors.New("stdin 推送必须指定完整目标文件名")
		}
		if !o.Quiet {
			fmt.Fprintln(os.Stderr, "从 stdin 推送 →", o.Remote)
		}
		return c.Put(o.Remote, os.Stdin, -1)
	}
	fi, err := os.Stat(o.Local)
	if err != nil {
		return err
	}
	if fi.IsDir() {
		if !o.Rec {
			return fmt.Errorf("%s 是目录，请加 -r 递归上传", o.Local)
		}
		return c.pushDir(o.Local, o.Remote, o)
	}
	// 目标是目录形式（以 / 结尾）时拼上文件名
	dst := o.Remote
	if strings.HasSuffix(dst, "/") {
		dst += filepath.Base(o.Local)
	}
	_, err = c.pushFile(o.Local, dst, o)
	return err
}

func (c *Client) pushDir(local, remote string, o PushOptions) error {
	base := filepath.Clean(local)
	var nUp, nSkip int
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, e := filepath.Rel(base, p)
		if e != nil {
			return e
		}
		remotePath := "/" + strings.TrimPrefix(remote, "/")
		if rel != "." {
			remotePath = remotePath + "/" + filepath.ToSlash(rel)
		}
		if d.IsDir() {
			return c.Mkcol(remotePath)
		}
		if strings.HasPrefix(d.Name(), ".fc-upload-") {
			return nil
		}
		skipped, e := c.pushFile(p, remotePath, o)
		if e != nil {
			return e
		}
		if skipped {
			nSkip++
		} else {
			nUp++
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !o.Quiet {
		fmt.Fprintf(os.Stderr, "目录 %s: 上传 %d 个，跳过 %d 个\n", local, nUp, nSkip)
	}
	return nil
}

// pushFile 返回是否因增量规则跳过。
func (c *Client) pushFile(local, remote string, o PushOptions) (bool, error) {
	fi, err := os.Stat(local)
	if err != nil {
		return false, err
	}
	if !o.Force {
		if re, err := c.Stat(remote); err == nil {
			if !re.IsDir && re.Size == fi.Size() && absDur(re.ModTime, fi.ModTime()) <= 2*time.Second {
				if !o.Quiet {
					fmt.Fprintf(os.Stderr, "跳过(未变) %s\n", remote)
				}
				return true, nil
			}
		} else if !errors.Is(err, ErrNoPath) {
			return false, err
		}
	}
	if !o.Quiet {
		fmt.Fprintf(os.Stderr, "上传 %s → %s (%s)\n", local, remote, humanSize(fi.Size()))
	}
	f, err := os.Open(local)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if err := c.Put(remote, f, fi.Size()); err != nil {
		return false, err
	}
	// 同步 mtime，保证下次增量判断生效
	_ = c.touchRemote(remote, fi.ModTime())
	return false, nil
}

// touchRemote 尽力设置远端 mtime（服务端未实现时静默忽略）。
func (c *Client) touchRemote(webPath string, t time.Time) error {
	resp, err := c.req("PROPPATCH", webPath,
		strings.NewReader(`<?xml version="1.0"?><D:propertyupdate xmlns:D="DAV:"><D:set><D:prop><x:exec-time xmlns:x="http://apache.org/dav/props/">`+
			t.UTC().Format(time.RFC3339)+`</x:exec-time></D:prop></D:set></D:propertyupdate>`),
		map[string]string{"Content-Type": "application/xml"})
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

type PullOptions struct {
	Remote string
	Local  string // 本地路径，"-" 表示 stdout
	Rec    bool
	Force  bool
	Quiet  bool
}

func (c *Client) Pull(o PullOptions) error {
	if !strings.HasPrefix(o.Remote, "/") {
		return fmt.Errorf("远端路径必须以 / 开头: %s", o.Remote)
	}
	entry, err := c.Stat(o.Remote)
	if err != nil {
		return err
	}
	if entry.IsDir {
		if !o.Rec {
			return fmt.Errorf("%s 是目录，请加 -r 递归下载", o.Remote)
		}
		if o.Local == "-" {
			// 目录无法走 stdout：未指定本地位置时默认下到 ./<目录名>
			o.Local = "."
		}
		return c.pullDir(entry, o)
	}
	if o.Local == "-" {
		_, err := c.Get(o.Remote, os.Stdout, 0)
		return err
	}
	dst := o.Local
	fi, err := os.Stat(dst)
	if err == nil && fi.IsDir() {
		dst = filepath.Join(dst, filepath.Base(o.Remote))
	} else if strings.HasSuffix(dst, string(os.PathSeparator)) {
		dst = filepath.Join(dst, filepath.Base(o.Remote))
	}
	_, err = c.pullFile(o.Remote, dst, o)
	return err
}

func (c *Client) pullDir(entry *Entry, o PullOptions) error {
	base := filepath.Base(strings.TrimSuffix(entry.Path, "/"))
	localRoot := o.Local
	if localRoot == "." {
		localRoot = base
	}
	var n, skipped int
	err := c.walk(entry.Path, func(e *Entry) error {
		rel, err := filepath.Rel(entry.Path, filepath.FromSlash(e.Path))
		if err != nil {
			rel = strings.TrimPrefix(e.Path, "/")
		}
		target := filepath.Join(localRoot, rel)
		if e.IsDir {
			return os.MkdirAll(target, 0o755)
		}
		done, err := c.pullFile(e.Path, target, o)
		if err != nil {
			return err
		}
		if done {
			n++
		} else {
			skipped++
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !o.Quiet {
		fmt.Fprintf(os.Stderr, "目录 %s: 下载 %d 个，跳过 %d 个 → %s\n", entry.Path, n, skipped, localRoot)
	}
	return nil
}

// pullFile 带断点续传：先写 <target>.part，完成后改名。返回是否实际下载。
func (c *Client) pullFile(remote, target string, o PullOptions) (bool, error) {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return false, err
	}
	entry, err := c.Stat(remote)
	if err != nil {
		return false, err
	}
	if !o.Force {
		if fi, err := os.Stat(target); err == nil && fi.Size() == entry.Size && fi.Size() > 0 {
			if !o.Quiet {
				fmt.Fprintf(os.Stderr, "跳过(已存在) %s\n", target)
			}
			return false, nil
		}
	}
	part := target + ".part"
	var resume int64
	if fi, err := os.Stat(part); err == nil {
		if fi.Size() <= entry.Size {
			resume = fi.Size()
		} else {
			os.Remove(part)
		}
	}
	mode := os.O_CREATE | os.O_WRONLY
	if resume > 0 {
		mode |= os.O_APPEND
	} else {
		mode |= os.O_TRUNC
	}
	if !o.Quiet {
		if resume > 0 {
			fmt.Fprintf(os.Stderr, "续传 %s → %s (%s/%s)\n", remote, target, humanSize(resume), humanSize(entry.Size))
		} else {
			fmt.Fprintf(os.Stderr, "下载 %s → %s (%s)\n", remote, target, humanSize(entry.Size))
		}
	}
	f, err := os.OpenFile(part, mode, 0o644)
	if err != nil {
		return false, err
	}
	n, err := c.Get(remote, f, resume)
	closeErr := f.Close()
	if err != nil {
		return false, fmt.Errorf("%w（保留 .part 可续传）", err)
	}
	if closeErr != nil {
		return false, closeErr
	}
	if resume+n != entry.Size {
		return false, fmt.Errorf("大小校验失败: 期望 %d 实得 %d", entry.Size, resume+n)
	}
	if err := os.Rename(part, target); err != nil {
		return false, err
	}
	return true, nil
}

// walk 递归遍历远端目录（Depth:1 逐级，兼容性好）。
func (c *Client) walk(webPath string, fn func(*Entry) error) error {
	entries, err := c.Propfind(webPath, "1")
	if err != nil {
		return err
	}
	for _, e := range entries {
		e := e
		// 目录（尾斜杠）：先回调再深入；自身条目（可能带/不带尾斜杠）跳过
		if strings.HasSuffix(e.Path, "/") && strings.TrimSuffix(e.Path, "/") != strings.TrimSuffix(webPath, "/") && e.Path != "/" {
			// 目录：先回调再深入
			if err := fn(&e); err != nil {
				return err
			}
			if err := c.walk(strings.TrimSuffix(e.Path, "/"), fn); err != nil {
				return err
			}
			continue
		}
		if strings.TrimSuffix(e.Path, "/") == strings.TrimSuffix(webPath, "/") {
			continue // 跳过自身
		}
		if err := fn(&e); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) Ls(webPath string, long bool) error {
	entries, err := c.Propfind(webPath, "1")
	if err != nil {
		return err
	}
	self := strings.TrimSuffix(webPath, "/")
	for _, e := range entries {
		if strings.TrimSuffix(e.Path, "/") == self {
			continue
		}
		name := e.Name
		if e.IsDir {
			name += "/"
		}
		if long {
			fmt.Printf("%-10s %8s  %-25s  %s\n",
				map[bool]string{true: "dir", false: "file"}[e.IsDir],
				humanSize(e.Size),
				e.ModTime.Format("2006-01-02 15:04:05"),
				name)
		} else {
			fmt.Println(name)
		}
	}
	return nil
}

func (c *Client) Cat(webPath string) error {
	return c.Pull(PullOptions{Remote: webPath, Local: "-", Quiet: true})
}

func (c *Client) Mkdir(webPath string, parents bool) error {
	if parents {
		parts := strings.Split(strings.Trim(webPath, "/"), "/")
		acc := ""
		for _, p := range parts {
			if p == "" {
				continue
			}
			acc += "/" + p
			if err := c.Mkcol(acc); err != nil {
				return err
			}
		}
		return nil
	}
	return c.Mkcol(webPath)
}

func (c *Client) Rm(webPath string, recursive bool) error {
	return c.Delete(webPath, recursive)
}

func (c *Client) Mv(src, dst string, force bool) error {
	return c.Move(src, dst, force)
}

func (c *Client) StatJSON(webPath string) error {
	e, err := c.Stat(webPath)
	if err != nil {
		return err
	}
	out := map[string]any{
		"path":     e.Path,
		"name":     e.Name,
		"is_dir":   e.IsDir,
		"size":     e.Size,
		"mtime":    e.ModTime.Format(time.RFC3339),
		"exists":   true,
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	fmt.Println(string(b))
	return nil
}

func (c *Client) Ping() error {
	reachable, authOK, err := c.PingStatus()
	if err != nil {
		return err
	}
	_ = reachable
	fmt.Printf("服务器 %s: 可达, 认证 %s\n", c.Base, map[bool]string{true: "有效", false: "无效"}[authOK])
	if !authOK {
		return ErrAuth
	}
	return nil
}

func absDur(a, b time.Time) time.Duration {
	d := a.Sub(b)
	if d < 0 {
		d = -d
	}
	return d
}

func humanSize(n int64) string {
	const u = 1024
	if n < u {
		return fmt.Sprintf("%dB", n)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	f := float64(n)
	i := -1
	for f >= u && i < len(units)-1 {
		f /= u
		i++
	}
	return fmt.Sprintf("%.1f%s", f, units[i])
}
