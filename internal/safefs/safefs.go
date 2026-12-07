// Package safefs 实现目录锁死的文件访问层：所有 Web 路径解析、符号链接校验、
// Windows 保留名过滤、原子写入都收敛在这里，WebDAV / WebUI / 任何通道共用。
package safefs

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

var (
	ErrEscape     = errors.New("路径越界：目标在共享根目录之外")
	ErrBadPath    = errors.New("非法路径")
	ErrNotFound   = errors.New("路径不存在")
	ErrExists     = errors.New("路径已存在")
	ErrNoParent   = errors.New("父目录不存在")
	ErrNotDir     = errors.New("不是目录")
	ErrSymlink    = errors.New("禁止符号链接")
	ErrVirtualRoot = errors.New("虚拟根：共享目录本身不可进行该操作")
	ErrCrossRoot  = errors.New("不允许跨共享目录操作")
)

// TempPrefix 是原子上传临时文件前缀，服务端启动时清理遗留。
const TempPrefix = ".fc-upload-"

// Root 多根模式下的一个共享目录。
type Root struct {
	Alias string // Web 路径首段
	Path  string // 绝对真实路径
}

type FS struct {
	Root  string // 单根模式（已 EvalSymlinks）
	Roots []Root // 多根模式，len>0 生效
}

func (f *FS) Multi() bool { return len(f.Roots) > 0 }

func New(root string) (*FS, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	rp, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, err
	}
	return &FS{Root: filepath.Clean(rp)}, nil
}

// NewMulti 多共享目录模式：/别名 → 磁盘目录，各自独立锁死。
func NewMulti(roots []Root) (*FS, error) {
	out := make([]Root, 0, len(roots))
	for _, r := range roots {
		abs, err := filepath.Abs(r.Path)
		if err != nil {
			return nil, err
		}
		if rp, e := filepath.EvalSymlinks(abs); e == nil {
			abs = rp
		}
		out = append(out, Root{Alias: r.Alias, Path: filepath.Clean(abs)})
	}
	return &FS{Roots: out}, nil
}

func (f *FS) findRoot(alias string) (int, bool) {
	for i, r := range f.Roots {
		if strings.EqualFold(r.Alias, alias) {
			return i, true
		}
	}
	return -1, false
}

// IsRootDir 判断已解析的绝对路径是否恰好是某个共享目录本身（别名层）。
func (f *FS) IsRootDir(abs string) bool {
	for _, r := range f.Roots {
		if strings.EqualFold(abs, r.Path) {
			return true
		}
	}
	return false
}

// reservedWindows Windows 保留设备名（含点后缀形式）。
var reservedWindows = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
}

func isReservedName(name string) bool {
	base := strings.ToLower(name)
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	if reservedWindows[base] {
		return true
	}
	if (strings.HasPrefix(base, "com") || strings.HasPrefix(base, "lpt")) && len(base) == 4 {
		if base[3] >= '1' && base[3] <= '9' {
			return true
		}
	}
	return false
}

// Resolve 把 Web 路径（如 /a/b.txt）解析为共享目录内绝对路径。
// 任何越界、非法形式返回 ErrEscape / ErrBadPath。
func (f *FS) Resolve(webPath string) (string, error) {
	_, abs, err := f.ResolveFull(webPath)
	return abs, err
}

// ResolveFull 额外返回所属共享目录索引（单根模式恒为 -1），供跨根校验。
// 多根模式下 Web 路径首段是共享目录别名；虚拟根 "/" 返回 ErrVirtualRoot。
func (f *FS) ResolveFull(webPath string) (int, string, error) {
	clean, err := sanitizeWebPath(webPath)
	if err != nil {
		return -1, "", err
	}
	if !f.Multi() {
		abs := filepath.Join(f.Root, filepath.FromSlash(clean))
		// 双保险：拼接结果必须在 Root 内
		if !within(f.Root, abs) {
			return -1, "", ErrEscape
		}
		if err := checkNoSymlink(f.Root, abs); err != nil {
			return -1, "", err
		}
		return -1, abs, nil
	}
	if clean == "/" {
		return -1, "", ErrVirtualRoot
	}
	segs := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	idx, ok := f.findRoot(segs[0])
	if !ok {
		return -1, "", ErrNotFound
	}
	rest := "/" + strings.Join(segs[1:], "/")
	rp := f.Roots[idx].Path
	abs := filepath.Join(rp, filepath.FromSlash(path.Clean(rest)))
	if !within(rp, abs) {
		return -1, "", ErrEscape
	}
	if err := checkNoSymlink(rp, abs); err != nil {
		return -1, "", err
	}
	return idx, abs, nil
}

// VirtualEntries 多根模式虚拟根 "/" 的目录条目（各共享别名）。
func (f *FS) VirtualEntries() []*Info {
	out := make([]*Info, 0, len(f.Roots))
	for _, r := range f.Roots {
		var mt int64
		if fi, err := os.Stat(r.Path); err == nil {
			mt = fi.ModTime().Unix()
		}
		out = append(out, &Info{Name: r.Alias, IsDir: true, ModTime: mt})
	}
	return out
}

// sanitizeWebPath 统一净化：反斜杠、控制字符、UNC/盘符/ADS、规范化、保留名。
func sanitizeWebPath(webPath string) (string, error) {
	p := webPath
	// 反斜杠统一为分隔符
	p = strings.ReplaceAll(p, "\\", "/")
	// 空字节、控制字符
	if strings.ContainsAny(p, "\x00") {
		return "", ErrBadPath
	}
	for _, r := range p {
		if r < 0x20 {
			return "", ErrBadPath
		}
	}
	// UNC / 盘符 / 设备前缀（冒号在 Windows 上一律非法：盘符、ADS 数据流）
	if strings.HasPrefix(p, "//") {
		return "", ErrEscape
	}
	if strings.Contains(p, ":") {
		return "", ErrEscape
	}
	if strings.HasPrefix(p, "?") || strings.Contains(p, "::") {
		return "", ErrEscape
	}
	// 规范化：path.Clean 会把 .. 折叠到根内，杜绝 ../ 逃逸
	clean := path.Clean("/" + strings.TrimPrefix(p, "/"))
	// 逐段校验保留名
	for _, seg := range strings.Split(strings.Trim(clean, "/"), "/") {
		if seg == "" {
			continue
		}
		if isReservedName(seg) {
			return "", fmt.Errorf("%w: Windows 保留名 %q", ErrBadPath, seg)
		}
	}
	return clean, nil
}

func within(root, target string) bool {
	if target == root {
		return true
	}
	sep := string(filepath.Separator)
	return strings.HasPrefix(target, root+sep)
}

// checkNoSymlink 检查 target 相对 root 的每一级，任何符号链接都拒绝。
func checkNoSymlink(root, target string) error {
	if target == root {
		return nil
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return ErrEscape
	}
	cur := root
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, seg)
		fi, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				break // 后续级不存在，无需再查
			}
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", ErrSymlink, cur)
		}
	}
	return nil
}

// ---------- 文件操作 ----------

type Info struct {
	Name    string
	Path    string // Web 路径
	IsDir   bool
	Size    int64
	ModTime int64 // unix seconds
}

func (f *FS) Stat(abs string) (*Info, error) {
	fi, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &Info{
		Name:    fi.Name(),
		IsDir:   fi.IsDir(),
		Size:    fi.Size(),
		ModTime: fi.ModTime().Unix(),
	}, nil
}

// ReadDir 列目录（跳过遗留临时文件）。
func (f *FS) ReadDir(abs string) ([]*Info, error) {
	des, err := os.ReadDir(abs)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNotFound
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	out := make([]*Info, 0, len(des))
	for _, de := range des {
		if strings.HasPrefix(de.Name(), TempPrefix) {
			continue
		}
		fi, err := de.Info()
		if err != nil {
			continue
		}
		out = append(out, &Info{
			Name:    de.Name(),
			IsDir:   de.IsDir(),
			Size:    fi.Size(),
			ModTime: fi.ModTime().Unix(),
		})
	}
	return out, nil
}

// Open 打开文件读。
func (f *FS) Open(abs string) (*os.File, *Info, error) {
	fi, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, err
	}
	if fi.IsDir() {
		return nil, nil, ErrNotDir
	}
	fp, err := os.Open(abs)
	if err != nil {
		return nil, nil, err
	}
	return fp, &Info{Name: fi.Name(), IsDir: false, Size: fi.Size(), ModTime: fi.ModTime().Unix()}, nil
}

// Put 原子写：先写同目录临时文件，成功后 rename。size 已知时预先检查上限。
func (f *FS) Put(abs string, r io.Reader, max int64) (int64, error) {
	dir := filepath.Dir(abs)
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, ErrNoParent
		}
		return 0, err
	}
	tmp, err := os.CreateTemp(dir, TempPrefix+"*")
	if err != nil {
		return 0, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // 成功 rename 后此句无效
	var lr io.Reader = r
	if max > 0 {
		lr = io.LimitReader(r, max+1)
	}
	n, err := io.Copy(tmp, lr)
	if err != nil {
		tmp.Close()
		return 0, err
	}
	if max > 0 && n > max {
		tmp.Close()
		return 0, fmt.Errorf("超过上传上限 %d 字节", max)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	// rename 覆盖在 Windows 上需要目标处理
	if _, err := os.Stat(abs); err == nil {
		if err := os.Remove(abs); err != nil {
			return 0, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return 0, err
	}
	if err := os.Rename(tmpName, abs); err != nil {
		return 0, err
	}
	return n, nil
}

func (f *FS) Mkdir(abs string) error {
	if _, err := os.Stat(abs); err == nil {
		return ErrExists
	}
	dir := filepath.Dir(abs)
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNoParent
		}
		return err
	}
	return os.Mkdir(abs, 0o755)
}

func (f *FS) MkdirAll(abs string) error {
	return os.MkdirAll(abs, 0o755)
}

// Remove 删除文件或目录；目录非空时 recursive=false 返回 ErrNotEmpty。
var ErrNotEmpty = errors.New("目录非空，未允许递归删除")

func (f *FS) Remove(abs string, recursive bool) error {
	fi, err := os.Lstat(abs)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	if !fi.IsDir() {
		return os.Remove(abs)
	}
	if !recursive {
		des, err := os.ReadDir(abs)
		if err != nil {
			return err
		}
		if len(des) > 0 {
			return ErrNotEmpty
		}
		return os.Remove(abs)
	}
	return os.RemoveAll(abs)
}

// Move 重命名/移动（同一 FS 内）。
func (f *FS) Move(src, dst string, overwrite bool) error {
	sfi, err := os.Lstat(src)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	if _, err := os.Stat(filepath.Dir(dst)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNoParent
		}
		return err
	}
	if dfi, err := os.Lstat(dst); err == nil {
		if !overwrite {
			return ErrExists
		}
		if dfi.IsDir() && !sfi.IsDir() {
			return fmt.Errorf("%w: 目标是目录", ErrExists)
		}
		if dfi.IsDir() && sfi.IsDir() {
			des, err := os.ReadDir(dst)
			if err != nil {
				return err
			}
			if len(des) > 0 {
				return fmt.Errorf("%w: 目标目录非空", ErrExists)
			}
			if err := os.Remove(dst); err != nil {
				return err
			}
		} else {
			if err := os.Remove(dst); err != nil {
				return err
			}
		}
	}
	return os.Rename(src, dst)
}

// Copy 复制文件（目录复制由调用方递归）。
func (f *FS) Copy(src, dst string) error {
	sfi, err := os.Stat(src)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotFound
		}
		return err
	}
	if sfi.IsDir() {
		return ErrNotDir
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	dir := filepath.Dir(dst)
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNoParent
		}
		return err
	}
	tmp, err := os.CreateTemp(dir, TempPrefix+"*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	tmp.Close()
	if _, err := os.Stat(dst); err == nil {
		os.Remove(dst)
	}
	return os.Rename(tmpName, dst)
}

// allRootPaths 单根或全部别名目录。
func (f *FS) allRootPaths() []string {
	if !f.Multi() {
		return []string{f.Root}
	}
	out := make([]string, 0, len(f.Roots))
	for _, r := range f.Roots {
		out = append(out, r.Path)
	}
	return out
}

// CleanStaleTemp 删除根目录树内遗留的上传临时文件，返回删除数量。
func (f *FS) CleanStaleTemp(walk func(msg string)) (int, error) {
	count := 0
	for _, root := range f.allRootPaths() {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // 跳过无法访问的项
			}
			if !d.IsDir() && strings.HasPrefix(d.Name(), TempPrefix) {
				if rmErr := os.Remove(p); rmErr == nil {
					count++
					if walk != nil {
						walk("清理遗留临时文件: " + p)
					}
				}
			}
			return nil
		})
		if err != nil {
			return count, err
		}
	}
	return count, nil
}

// DiskUsage 统计根目录占用（字节数与文件数），最多统计 maxFiles 个。
func (f *FS) DiskUsage(maxFiles int) (bytes int64, files int, err error) {
	for _, root := range f.allRootPaths() {
		err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if !d.IsDir() {
				files++
				if fi, e := d.Info(); e == nil {
					bytes += fi.Size()
				}
				if maxFiles > 0 && files >= maxFiles {
					return filepath.SkipAll
				}
			}
			return nil
		})
		if err != nil {
			return
		}
		if maxFiles > 0 && files >= maxFiles {
			return
		}
	}
	return
}
