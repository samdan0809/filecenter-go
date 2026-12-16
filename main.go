// filecenter —— 局域网文件中心（单二进制双角色：serve 服务端 / 其余子命令客户端）。
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"

	"filecenter/internal/client"
	"filecenter/internal/config"
	"filecenter/internal/gui"
	"filecenter/internal/mount"
	"filecenter/internal/server"
	"filecenter/internal/shellmenu"
)

const usage = `filecenter —— 局域网文件中心（WebDAV 底座，零依赖单二进制）

服务端（主节点）:
	filecenter serve -c config.toml|config.yaml  启动中心节点（WebDAV + WebUI）
	# 多共享目录：root.soft = "D:/soft"  root.work = "E:/work"（Web 路径首段即别名）

客户端（任意节点，含主节点自身）:
  filecenter push  <本地|- > <远端> [-r] [-f] [-q]     上传（- 读 stdin）
  filecenter pull  <远端> <本地|-> [-r] [-f] [-q]      下载（- 写 stdout）
  filecenter ls    [-l] <远端>                         列目录
  filecenter cat   <远端>                              输出到 stdout
  filecenter mkdir <远端> [-p]                         建目录
  filecenter rm    <远端> [-r]                         删除
  filecenter mv    <远端A> <远端B> [-f]                移动/改名
  filecenter stat  <远端>                              元信息 JSON
  filecenter ping                                      测连通与口令

挂载（Windows 自动处理 WebClient/注册表；其他平台给指引）:
  filecenter mount   [--drive Z:] [--fix] [--persist]
  filecenter unmount <盘符> | --all
  filecenter mounts

可视化客户端（本地代理+浏览器界面，凭据自动注入）:
  filecenter gui  [-s 站点|--server ... --user ... --token ...] [--port N] [--no-browser]

右键菜单（Windows，资源管理器中“发送到filecenter服务端”）:
  filecenter context add    [-s 站点|--server URL --user U --token T] [--remote /上传目录] [--system]
  filecenter context remove [--system]     注销右键菜单
  filecenter context status [--system]     查看注册状态
  # --system = 所有用户(HKLM,需管理员)，默认仅当前用户(HKCU)

连接参数（客户端命令通用）:
   client.yaml 配置多站点后直接用 -s 站点名（无需 --server/--token）:
     default_site: home
     site.home.server: http://192.168.1.10:6266
     site.home.token:  xxx
   查找顺序：当前目录 client.yaml|toml → 程序所在目录（全局）
   --server http://IP:PORT   或环境变量 FILECENTER_SERVER
   --token  <口令>           或环境变量 FILECENTER_TOKEN

退出码: 0 成功 / 1 其他 / 2 认证失败 / 3 路径不存在 / 4 网络错误
示例:
   filecenter pull -s home /winrar .
   tar czf - ./dist | filecenter push -s lab - /builds/app.tgz
   filecenter pull /configs/prod.yaml - | grep timeout
`

func main() {
	if len(os.Args) < 2 {
		fmt.Print(usage)
		os.Exit(1)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	var err error
	switch cmd {
	case "serve":
		err = runServe(args)
	case "push":
		err = runPush(args)
	case "pull":
		err = runPull(args)
	case "ls":
		err = runLs(args)
	case "cat":
		err = runCat(args)
	case "mkdir":
		err = runMkdir(args)
	case "rm":
		err = runRm(args)
	case "mv":
		err = runMv(args)
	case "stat":
		err = runStat(args)
	case "ping":
		err = runPing(args)
	case "mount":
		err = runMount(args)
	case "gui":
		err = runGui(args)
	case "unmount":
		err = runUnmount(args)
	case "mounts":
		err = runMounts(args)
	case "context", "contextmenu", "shellmenu":
		err = runContext(args)
	case shellmenu.SendVerb: // 右键菜单调用的隐藏子命令
		err = runSend(args)
	case "help", "-h", "--help":
		fmt.Print(usage)
	case "version":
		fmt.Println("filecenter", server.Version, runtime.GOOS+"/"+runtime.GOARCH)
	default:
		fmt.Fprintf(os.Stderr, "未知命令 %q\n\n%s", cmd, usage)
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		os.Exit(client.ExitCode(err))
	}
}

// ---------- serve ----------

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	conf := fs.String("c", "config.toml", "配置文件路径")
	_ = parsePermissive(fs, args)
	cfg, err := config.Load(*conf)
	if err != nil {
		return err
	}
	if cfg.UsersFile == "" {
		cfg.UsersFile = filepath.Join(filepath.Dir(*conf), "users.yaml")
	}
	cfg.ApplyEnv()
	srv, err := server.New(cfg)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return srv.Run(ctx)
}

// ---------- 客户端公共 ----------

type clientFlags struct {
	server *string
	user   *string
	token  *string
	site   *string
}

func addClientFlags(fs *flag.FlagSet) clientFlags {
	return clientFlags{
		server: fs.String("server", "", "中心节点地址，如 http://192.168.1.10:6266"),
		user:   fs.String("user", "", "用户名（空 = 口令即管理员 token）"),
		token:  fs.String("token", "", "访问口令"),
		site:   fs.String("s", "", "站点名（client.yaml 中定义）"),
	}
}

var (
	clientCfgOnce  sync.Once
	clientCfgCache *config.ClientConfig
)

func clientConfig() *config.ClientConfig {
	clientCfgOnce.Do(func() { clientCfgCache = config.FindClientConfig() })
	return clientCfgCache
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// resolveConn 解析连接参数。优先级：
// 显式 -s 站点 > --server/--user/--token > 环境变量 > 默认/唯一站点。
// 未指定 -s 时，环境变量视为显式意图，优先于配置文件站点。
func resolveConn(cf clientFlags) (server, user, token string, err error) {
	cc := clientConfig()
	pickSite := func() *config.Site {
		if cc == nil {
			return nil
		}
		if *cf.site != "" {
			s, ok := cc.Find(*cf.site)
			if !ok {
				names := make([]string, 0, len(cc.Sites))
				for _, x := range cc.Sites {
					names = append(names, x.Name)
				}
				err = fmt.Errorf("站点 %q 不存在（client 配置中已有: %s）", *cf.site, strings.Join(names, ", "))
				return nil
			}
			return s
		}
		// 自动选择：default_site 或唯一站点（仅在未给 server 时）
		if *cf.server != "" || os.Getenv("FILECENTER_SERVER") != "" {
			return nil
		}
		if cc.DefaultSite != "" {
			s, _ := cc.Find(cc.DefaultSite)
			return s
		}
		if len(cc.Sites) == 1 {
			return &cc.Sites[0]
		}
		return nil
	}
	site := pickSite()
	if err != nil {
		return "", "", "", err
	}
	envUser := os.Getenv("FILECENTER_USER")
	explicitSite := *cf.site != ""
	if site != nil {
		if explicitSite {
			server = firstNonEmpty(*cf.server, site.Server)
			user = firstNonEmpty(*cf.user, site.User)
			token = firstNonEmpty(*cf.token, site.Token)
		} else {
			server = firstNonEmpty(*cf.server, os.Getenv("FILECENTER_SERVER"), site.Server)
			user = firstNonEmpty(*cf.user, envUser, site.User)
			token = firstNonEmpty(*cf.token, os.Getenv("FILECENTER_TOKEN"), site.Token)
		}
	} else {
		server = firstNonEmpty(*cf.server, os.Getenv("FILECENTER_SERVER"))
		user = firstNonEmpty(*cf.user, envUser)
		token = firstNonEmpty(*cf.token, os.Getenv("FILECENTER_TOKEN"))
	}
	if server == "" {
		return "", "", "", fmt.Errorf("未指定中心地址：用 --server，或在 client.yaml 配置站点后以 -s 选择（查找顺序：当前目录 → 程序目录）")
	}
	return server, user, token, nil
}

// newClient 在 fs.Parse 之后调用，保证命令行参数已生效。
func newClient(cf clientFlags) (*client.Client, error) {
	server, user, token, err := resolveConn(cf)
	if err != nil {
		return nil, err
	}
	return client.ClientFrom(server, user, token)
}

// parsePermissive 允许 flag 写在位置参数之后（如 `push a.txt /r -q`）：
// 把 flag 令牌（连同其取值）移到最前再交给标准 flag 解析。
// 单独的 "-"（stdin/stdout 占位）与以 "/" 开头的远端路径不受影响。
func parsePermissive(fs *flag.FlagSet, args []string) error {
	var flags, rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-" || !strings.HasPrefix(a, "-") {
			rest = append(rest, a)
			continue
		}
		if strings.Contains(a, "=") {
			flags = append(flags, a)
			continue
		}
		flags = append(flags, a)
		name := strings.TrimLeft(a, "-")
		if f := fs.Lookup(name); f != nil {
			if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); !ok || !bf.IsBoolFlag() {
				if i+1 < len(args) {
					i++
					flags = append(flags, args[i])
				}
			}
		}
	}
	return fs.Parse(append(flags, rest...))
}

// ---------- 子命令 ----------

func runPush(args []string) error {
	fs := flag.NewFlagSet("push", flag.ExitOnError)
	cf := addClientFlags(fs)
	rec := fs.Bool("r", false, "递归目录")
	force := fs.Bool("f", false, "强制覆盖（跳过增量判断）")
	quiet := fs.Bool("q", false, "静默")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "用法: filecenter push [--server URL --token T] <本地|-> <远端> [-r] [-f] [-q]")
	}
	if err := parsePermissive(fs, args); err != nil {
		return err
	}
	c, err := newClient(cf)
	if err != nil {
		return err
	}
	if fs.NArg() != 2 {
		fs.Usage()
		os.Exit(1)
	}
	return c.Push(client.PushOptions{Local: fs.Arg(0), Remote: fs.Arg(1), Rec: *rec, Force: *force, Quiet: *quiet})
}

func runPull(args []string) error {
	fs := flag.NewFlagSet("pull", flag.ExitOnError)
	cf := addClientFlags(fs)
	out := fs.String("o", "", "输出文件（等价于位置参数）")
	rec := fs.Bool("r", false, "递归目录")
	force := fs.Bool("f", false, "强制重下")
	quiet := fs.Bool("q", false, "静默")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "用法: filecenter pull [--server URL --token T] <远端> <本地|-> [-r] [-f] [-q] [-o 文件]")
	}
	if err := parsePermissive(fs, args); err != nil {
		return err
	}
	c, err := newClient(cf)
	if err != nil {
		return err
	}
	if fs.NArg() < 1 {
		fs.Usage()
		os.Exit(1)
	}
	local := "-"
	if fs.NArg() >= 2 {
		local = fs.Arg(1)
	}
	if *out != "" {
		local = *out
	}
	return c.Pull(client.PullOptions{Remote: fs.Arg(0), Local: local, Rec: *rec, Force: *force, Quiet: *quiet})
}

func runLs(args []string) error {
	fs := flag.NewFlagSet("ls", flag.ExitOnError)
	cf := addClientFlags(fs)
	long := fs.Bool("l", false, "详细信息")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, "用法: filecenter ls [--server URL --token T] [-l] <远端目录>") }
	if err := parsePermissive(fs, args); err != nil {
		return err
	}
	c, err := newClient(cf)
	if err != nil {
		return err
	}
	p := "/"
	if fs.NArg() > 0 {
		p = fs.Arg(0)
	}
	return c.Ls(p, *long)
}

func runCat(args []string) error {
	fs := flag.NewFlagSet("cat", flag.ExitOnError)
	cf := addClientFlags(fs)
	fs.Usage = func() { fmt.Fprintln(os.Stderr, "用法: filecenter cat [--server URL --token T] <远端文件>") }
	if err := parsePermissive(fs, args); err != nil {
		return err
	}
	c, err := newClient(cf)
	if err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		os.Exit(1)
	}
	return c.Cat(fs.Arg(0))
}

func runMkdir(args []string) error {
	fs := flag.NewFlagSet("mkdir", flag.ExitOnError)
	cf := addClientFlags(fs)
	p := fs.Bool("p", false, "递归创建")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "用法: filecenter mkdir [--server URL --token T] <远端目录> [-p]")
	}
	if err := parsePermissive(fs, args); err != nil {
		return err
	}
	c, err := newClient(cf)
	if err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		os.Exit(1)
	}
	return c.Mkdir(fs.Arg(0), *p)
}

func runRm(args []string) error {
	fs := flag.NewFlagSet("rm", flag.ExitOnError)
	cf := addClientFlags(fs)
	rec := fs.Bool("r", false, "递归删除目录")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, "用法: filecenter rm [--server URL --token T] <远端路径> [-r]") }
	if err := parsePermissive(fs, args); err != nil {
		return err
	}
	c, err := newClient(cf)
	if err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		os.Exit(1)
	}
	return c.Rm(fs.Arg(0), *rec)
}

func runMv(args []string) error {
	fs := flag.NewFlagSet("mv", flag.ExitOnError)
	cf := addClientFlags(fs)
	force := fs.Bool("f", false, "覆盖已存在目标")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "用法: filecenter mv [--server URL --token T] <远端A> <远端B> [-f]")
	}
	if err := parsePermissive(fs, args); err != nil {
		return err
	}
	c, err := newClient(cf)
	if err != nil {
		return err
	}
	if fs.NArg() != 2 {
		fs.Usage()
		os.Exit(1)
	}
	return c.Mv(fs.Arg(0), fs.Arg(1), *force)
}

func runStat(args []string) error {
	fs := flag.NewFlagSet("stat", flag.ExitOnError)
	cf := addClientFlags(fs)
	fs.Usage = func() { fmt.Fprintln(os.Stderr, "用法: filecenter stat [--server URL --token T] <远端路径>") }
	if err := parsePermissive(fs, args); err != nil {
		return err
	}
	c, err := newClient(cf)
	if err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		os.Exit(1)
	}
	return c.StatJSON(fs.Arg(0))
}

func runPing(args []string) error {
	fs := flag.NewFlagSet("ping", flag.ExitOnError)
	cf := addClientFlags(fs)
	if err := parsePermissive(fs, args); err != nil {
		return err
	}
	c, err := newClient(cf)
	if err != nil {
		return err
	}
	return c.Ping()
}

// ---------- gui（可视化客户端） ----------

func runGui(args []string) error {
	fs := flag.NewFlagSet("gui", flag.ExitOnError)
	cf := addClientFlags(fs)
	port := fs.Int("port", 0, "本地端口（0 = 自动挑选空闲端口）")
	noBrowser := fs.Bool("no-browser", false, "不自动打开浏览器，仅打印地址")
	if err := parsePermissive(fs, args); err != nil {
		return err
	}
	server, user, token, err := resolveConn(cf)
	if err != nil {
		return err
	}
	// 站点列表：client.yaml 全部站点 + （如显式给了 --server）"命令行"项
	var sites []gui.Target
	defName := ""
	if cc := clientConfig(); cc != nil {
		for _, s := range cc.Sites {
			sites = append(sites, gui.Target{Name: s.Name, Server: s.Server, User: s.User, Token: s.Token})
			if s.Server == server && s.Token == token {
				defName = s.Name
			}
		}
	}
	if defName == "" {
		sites = append([]gui.Target{{Name: "命令行", Server: server, User: user, Token: token}}, sites...)
		defName = "命令行"
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return gui.Run(ctx, gui.Options{Port: *port, Silent: *noBrowser, Sites: sites, DefaultSite: defName})
}

// ---------- mount ----------

func runMount(args []string) error {
	fs := flag.NewFlagSet("mount", flag.ExitOnError)
	cf := addClientFlags(fs)
	drive := fs.String("drive", "", "盘符，如 Z（空 = 自动从 Z 往回挑）")
	fix := fs.Bool("fix", false, "自动修复 WebClient 服务/注册表（需管理员）")
	persist := fs.Bool("persist", false, "登录后自动重连")
	if err := parsePermissive(fs, args); err != nil {
		return err
	}
	server, user, token, err := resolveConn(cf)
	if err != nil {
		return err
	}
	// 挂载前先用 ping 诊断，net use 报错模糊
	c, err := client.ClientFrom(server, user, token)
	if err != nil {
		return err
	}
	reachable, authOK, err := c.PingStatus()
	if err != nil || !reachable {
		return fmt.Errorf("中心节点不可达: %v", err)
	}
	if !authOK {
		return client.ErrAuth
	}
	return mount.Mount(mount.Options{Server: server, User: user, Token: token, Drive: *drive, Fix: *fix, Persist: *persist})
}

func runUnmount(args []string) error {
	fs := flag.NewFlagSet("unmount", flag.ExitOnError)
	serverF := fs.String("server", os.Getenv("FILECENTER_SERVER"), "只卸载指向该中心的映射（--all 时可选）")
	all := fs.Bool("all", false, "卸载全部指向 /dav 的本工具映射")
	if err := parsePermissive(fs, args); err != nil {
		return err
	}
	drive := ""
	if fs.NArg() > 0 {
		drive = fs.Arg(0)
	}
	return mount.Unmount(drive, *all, *serverF)
}

func runMounts(args []string) error {
	list, err := mount.List()
	if err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Println("当前没有 WebDAV 网络映射")
		return nil
	}
	for _, m := range list {
		fmt.Printf("%s -> %s\n", m.Drive, m.Remote)
	}
	return nil
}

// ---------- context（资源管理器右键菜单） ----------

func runContext(args []string) error {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "用法: filecenter context add|remove|status [--system]")
		os.Exit(1)
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "add", "install":
		return runContextAdd(rest)
	case "remove", "uninstall", "delete":
		return runContextRemove(rest)
	case "status", "show":
		return runContextStatus(rest)
	default:
		return fmt.Errorf("未知 context 子命令 %q（可用 add / remove / status）", sub)
	}
}

// chosenSite 推断最终使用的站点名：注册时保存站点名而不是口令，菜单随 client.yaml 更新。
func chosenSite(cf clientFlags) string {
	if *cf.site != "" {
		return *cf.site
	}
	if *cf.server != "" || os.Getenv("FILECENTER_SERVER") != "" {
		return ""
	}
	cc := clientConfig()
	if cc == nil {
		return ""
	}
	if cc.DefaultSite != "" {
		if _, ok := cc.Find(cc.DefaultSite); ok {
			return cc.DefaultSite
		}
	}
	if len(cc.Sites) == 1 {
		return cc.Sites[0].Name
	}
	return ""
}

func runContextAdd(args []string) error {
	fs := flag.NewFlagSet("context add", flag.ExitOnError)
	cf := addClientFlags(fs)
	remote := fs.String("remote", shellmenu.DefaultRemote, "上传到中心的目标目录（远端路径，/ 开头）")
	system := fs.Bool("system", false, "为所有用户注册（HKLM，需管理员；默认仅当前用户 HKCU）")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "用法: filecenter context add [-s 站点|--server URL --user U --token T] [--remote /上传目录] [--system]")
	}
	if err := parsePermissive(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		fs.Usage()
		os.Exit(1)
	}
	if err := shellmenu.RemoteOK(*remote); err != nil {
		return err
	}
	server, user, token, err := resolveConn(cf)
	if err != nil {
		return err
	}
	if _, err := client.ClientFrom(server, user, token); err != nil {
		return err
	}
	exe, err := shellmenu.ExePath()
	if err != nil {
		return err
	}
	o := shellmenu.Options{
		Exe: exe, Site: chosenSite(cf), Server: server, User: user, Token: token,
		Remote: *remote, System: *system,
	}
	if err := shellmenu.Install(o); err != nil {
		return err
	}
	scope := "当前用户"
	if *system {
		scope = "所有用户"
	}
	fmt.Printf("已注册右键菜单「%s」（%s）\n", shellmenu.MenuTitle, scope)
	fmt.Printf("  上传目标: %s/<原文件名或文件夹名>\n", strings.TrimRight(*remote, "/"))
	if o.Site != "" {
		fmt.Printf("  使用站点: %s（凭据仍从 client.yaml 读取）\n", o.Site)
	} else {
		fmt.Printf("  使用地址: %s\n", server)
	}
	fmt.Printf("  菜单命令: %s\n", o.CommandLine())
	fmt.Println("提示: 移动/删除 filecenter.exe 后需重新执行 context add；注销用 filecenter context remove")
	return nil
}

func runContextRemove(args []string) error {
	fs := flag.NewFlagSet("context remove", flag.ExitOnError)
	system := fs.Bool("system", false, "注销所有用户范围（HKLM，需管理员）")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, "用法: filecenter context remove [--system]") }
	if err := parsePermissive(fs, args); err != nil {
		return err
	}
	if err := shellmenu.Uninstall(shellmenu.Options{System: *system}); err != nil {
		return err
	}
	fmt.Println("已注销右键菜单「" + shellmenu.MenuTitle + "」")
	return nil
}

func runContextStatus(args []string) error {
	fs := flag.NewFlagSet("context status", flag.ExitOnError)
	system := fs.Bool("system", false, "查看所有用户范围（HKLM）")
	fs.Usage = func() { fmt.Fprintln(os.Stderr, "用法: filecenter context status [--system]") }
	if err := parsePermissive(fs, args); err != nil {
		return err
	}
	return shellmenu.Status(shellmenu.Options{System: *system})
}

// runSend 隐藏子命令：由右键菜单调用，把选中的文件/文件夹上传到中心。
func runSend(args []string) error {
	fs := flag.NewFlagSet(shellmenu.SendVerb, flag.ExitOnError)
	cf := addClientFlags(fs)
	remote := fs.String("remote", shellmenu.DefaultRemote, "上传目标目录")
	alert := fs.Bool("alert", false, "失败时弹窗提示（右键菜单注册时自动带上）")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "用法: filecenter __send [--alert] [-s 站点|--server URL --token T] [--remote /上传目录] <本地文件...>")
	}
	if err := parsePermissive(fs, args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return fmt.Errorf("没有待发送的文件或文件夹")
	}
	c, err := newClient(cf)
	if err != nil {
		return err
	}
	err = shellmenu.Send(c, fs.Args(), *remote)
	if err != nil && *alert {
		shellmenu.Alert("发送到filecenter失败", err.Error())
	}
	return err
}
