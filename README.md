# filecenter —— 局域网文件中心

零依赖单二进制（纯 Go 标准库），一个中心节点 + N 个客户端节点：

- **主节点**：`filecenter serve` 启动服务端，浏览器打开 WebUI 管理（浏览/上传文件与文件夹/删除/改名/状态面板）
- **其他节点**：拷贝同一个 exe，用 CLI 子命令通过 **stdin/stdout 管道** 读写中心
- **可视化客户端**：`filecenter gui` 本地起代理 + 自动开浏览器，普通用户零门槛拖拽操作
- **挂载**：`filecenter mount` 一键把中心映射为本地盘符
- **协议**：WebDAV（RFC 4918），rclone / Windows 映射盘等标准客户端天然兼容
- **安全**：所有访问锁死在配置的根目录内，路径逃逸、符号链接、Windows 异常路径全部拦截；口令恒定时间比较

需求与设计详见 [docs/需求分析.md](docs/需求分析.md)。

## 构建

```
go build -o filecenter.exe .
```

## 服务端（主节点）

1. 编辑 `config.yaml`（或 `config.toml`，两种格式均支持）：

```yaml
listen: ":8080"        # 监听地址
root: "E:/share"       # 共享根目录（唯一可见世界）
token: "change-me"     # 口令；建议用环境变量 FILECENTER_TOKEN 覆盖
```

多共享目录：注释掉 `root`，改用 `root.<别名>`，Web 路径首段即别名（`/dav/soft/...`），
虚拟根 `/dav/` 自动列出全部别名；各目录独立锁死，禁止跨目录 MOVE/COPY，别名层本身不可删改：

```yaml
root.soft: "d:/soft"
root.work: "e:/work"
```

2. 启动：

```
filecenter serve -c config.yaml
```

或双击 `run.bat`。

- WebUI: `http://IP:端口/`，用口令登录
- WebDAV: `http://IP:端口/dav/`，Basic 认证（用户名任意，密码 = 口令）
- 健康检查: `GET /healthz`（免认证）

## 客户端命令速查

> **完整参数表、行为细节与多 shell 示例见 [docs/CLI使用说明.md](docs/CLI使用说明.md)**——
> 每个命令的 `-r/-f/-q/-p/-o/-l` 含义、增量/覆盖/续传规则、组合配方都在里面。

```
filecenter ping                        # 测连通与认证（脚本先跑这个）
filecenter ls [-l] /dir                # 列目录
filecenter stat /path                  # 元信息 JSON
filecenter cat /file                   # 读到 stdout
filecenter push [-r] [-f] [-q] <本地|-> /远端    # 上传（- 读 stdin）
filecenter pull [-r] [-f] [-q] [-o 本地] /远端   # 下载（- 写 stdout，中断自动续传）
filecenter mkdir /dir -p               # 建目录
filecenter rm /path -r                 # 删除
filecenter mv /a /b -f                 # 移动/改名
filecenter mount -s main               # 映射为本地盘（Windows）
```

连接参数：`--server/--user/--token`，或 `client.yaml` 多站点 + `-s 站点名`（查找顺序：
当前目录 → 程序目录；优先级：命令行 > `-s` > 环境变量 > `default_site` > 唯一站点自动选中）：

```yaml
default_site: main
site.main.server: "http://192.168.1.10:6266"
site.main.token:  "xxx"
```

脚本契约：退出码 `0` 成功 / `1` 其他 / `2` 认证失败 / `3` 路径不存在 / `4` 网络错误；
stdout 只有数据，进度与错误走 stderr——管道纯净，同名上传默认按 大小+mtime 增量跳过，`-f` 强制覆盖。

## 可视化客户端（gui）

给不想敲命令的同事用的图形界面。**零新依赖**：exe 在本地 `127.0.0.1` 起一个迷你代理，
自动打开浏览器即是文件管理器；请求经代理转发到中心 `/dav/`，认证头自动注入（凭据来自
client.yaml 站点或命令行），页面同域无跨域问题，用户完全不用输地址和口令。

```
filecenter gui                  # 用 client.yaml 的 default_site（或唯一站点）
filecenter gui -s lab           # 指定站点
filecenter gui --server http://192.168.1.10:6266 --token xxx   # 临时连一个中心
filecenter gui --port 8000 --no-browser                        # 固定端口、不开浏览器（配合 nginx/远程访问时用）
```

界面功能：

- 目录浏览 / 面包屑导航 / 排序（目录优先）
- **上传文件**、**上传整个文件夹**（保留目录结构；拖拽也支持直接扔文件夹进来，
  浏览器通过 `webkitdirectory` / `webkitGetAsEntry` 递归枚举，客户端自动先建父目录再并发上传）
- 下载（点文件名预览或点"下载"保存）、新建目录、改名、删除（二次确认）
- 顶部**站点下拉框**：client.yaml 里的多个中心随时切换，切换即刷新
- 中心不可达时给出明确错误（而不是白屏）

说明：

- 只监听 `127.0.0.1`，凭据不经过第三方；关窗口/`Ctrl+C` 即退出
- `--port` 固定后可从局域网其他设备访问（自行评估安全），默认随机端口最安全
- 服务端不需要任何额外配置或开启它的管理 WebUI

## 账号与权限

- **管理员**：`config.yaml` 的 `token` 保留为超级管理员口令（用户名任意/留空）——全目录读写 + WebUI 用户管理
- **普通用户**：WebUI 顶栏「用户管理」添加（仅管理员可见），属性：
  - `rw`：读写 / 只读
  - `roots`：允许的共享目录别名，逗号分隔；空 = 全部（单根模式下该项无意义）
  - `pass`：密码，落盘支持明文或 `sha256:<hex>`
- 用户库存于 `users.yaml`（与配置文件同目录，`users_file` 可改），WebUI 修改即时生效并回写
- 执行点：目录不在白名单 → 403；只读用户 PUT/MKCOL/DELETE/MOVE/COPY → 403；虚拟根列表按权限过滤
- 客户端用账号：`--user 名字 --token 密码`，或 client.yaml 站点加 `user` 字段；`mount` 同样支持（net use 带用户名）

## 一键挂载（Windows）

```
filecenter mount              # 自动挑空闲盘符
filecenter mount --drive Z    # 指定盘符
filecenter unmount Z
filecenter mounts             # 列出映射
```

Windows 原生映射 WebDAV 有三个已知坑，mount 前会自动检测：

| 问题 | 现象 | 修复 |
|---|---|---|
| WebClient 服务未启动 | net use 报系统错误 53/67 | 管理员运行 `filecenter mount --fix`（自动 `sc config WebClient start= auto` + 启动服务） |
| 非 HTTPS 端点拒绝 Basic 认证 | 报错“用户名或密码不正确” | `--fix` 写注册表 `UseBasicAuth=1` 后重启 WebClient |
| 单文件 50MB 上限 | 大文件复制失败 | `--fix` 调大 `FileSizeLimitInBytes` |

不带 `--fix` 时只检测并打印可复制的手工命令。挂载盘走系统 WebClient，大文件传输慢于 CLI 直传，重负载/脚本场景请优先 push/pull。

> Linux / macOS 不封装系统挂载：运行 `filecenter mount` 会打印 rclone / davfs2（Linux）或访达"连接服务器"（macOS）的现成命令，照着执行即可。

## 右键菜单：发送到filecenter服务端（Windows）

把同一个 exe 注册成资源管理器右键菜单，右键文件/文件夹即可上传到中心，适合给不想敲命令的同事批量装：

```
filecenter context add -s main                 # 用 client.yaml 站点（推荐：口令留在配置里）
filecenter context add --server http://IP:6266 --token xxx --remote /upload
filecenter context status                      # 查看已注册的菜单命令
filecenter context remove                      # 注销
filecenter context add --system / remove --system   # 所有用户(HKLM，需管理员)；默认仅当前用户(HKCU)
```

- 上传位置是 `<remote>/<原文件名或文件夹名>`，文件夹递归并保留结构；多选时逐项上传。
- 目标目录自动逐级创建（已存在则复用），无需事先手工建目录。
- 注册写入的是 `filecenter.exe` 的绝对路径；移动/删除 exe 后重新执行 `context add`。
- 菜单项内部调用隐藏子命令 `__send`；失败时会弹窗提示（仅菜单调用带 `--alert`）。

## macOS 快速开始

发布物是**单二进制**（无安装包、无需安装）：Apple Silicon（M1~M4）用 `filecenter-darwin-arm64`，Intel 用 `filecenter-darwin-amd64`。

一键脚本（下载 → 授权 → 去隔离 → 装入 PATH）：

```
curl -fsSL https://raw.githubusercontent.com/samdan0809/filecenter-go/main/scripts/install-mac.sh | bash
# GitHub 慢/不通时：从 gitee 仓库页手动下载 install-mac.sh 和对应二进制，再执行：
FC_LOCAL=./filecenter-darwin-arm64 bash install-mac.sh
```

手动三步等价：

```
chmod +x filecenter-darwin-arm64
sudo mv filecenter-darwin-arm64 /usr/local/bin/filecenter
xattr -d com.apple.quarantine /usr/local/bin/filecenter   # 去 Gatekeeper「无法验证开发者」拦截
```

未做开发者签名（需 $99/年 Apple 账号），首次运行被 Gatekeeper 拦属正常，去隔离或 系统设置→隐私与安全性→仍要打开 即可。挂载走 访达 → 前往 → 连接服务器 → `http://中心IP:6266/dav`，或 `filecenter mount` 查看 rclone 指引。

## Linux 部署

服务端与 CLI 均为纯标准库，支持 `linux/amd64`、`linux/arm64`（NAS/树莓派）。从 [Releases](https://github.com/samdan0809/filecenter-go/releases) 下载对应二进制：

```
sudo install -m755 filecenter-linux-amd64 /usr/local/bin/filecenter
filecenter serve -c config.yaml
```

开机自启 / 后台运行用 systemd，模板见 [docs/filecenter.service](docs/filecenter.service)，含运行用户、`EnvironmentFile` 注入 `FILECENTER_TOKEN`、安全加固（`ProtectSystem=strict` 等）。按模板顶部注释七步即可上线。

注意：Linux 文件系统区分大小写，`config.yaml` 的 `root` 要写 Linux 风格路径（如 `/srv/share`），不能沿用 Windows 的 `d:/soft`。

## 测试

```
go test ./...            # 单元测试（目录逃逸用例集 + WebDAV 协议集成）
bash scripts/e2e.sh      # 端到端回归（Git Bash；构建→起服→MD5 往返→逃逸攻击→WebUI→退出码）
```

## 模块结构

```
main.go                    子命令分发
internal/config            配置加载（.toml / .yaml 扁平格式）
internal/safefs            目录锁死 + 原子上传（核心安全层）
internal/webdav            纯标准库 WebDAV 服务端
internal/server            认证/日志/WebUI/healthz/优雅退出
internal/client            CLI 客户端（管道/递归增量/断点续传）
internal/mount             Windows net use 封装与自检修复
```
