# filecenter —— 局域网文件中心

零依赖单二进制（纯 Go 标准库），一个中心节点 + N 个客户端节点：

- **主节点**：`filecenter serve` 启动服务端，浏览器打开 WebUI 管理（浏览/上传/删除/改名/状态面板）
- **其他节点**：拷贝同一个 exe，用 CLI 子命令通过 **stdin/stdout 管道** 读写中心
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

## 客户端（任意节点，含主节点自身）

连接参数：`--server URL --token 口令`，或环境变量 `FILECENTER_SERVER` / `FILECENTER_TOKEN`。
远端路径一律以 `/` 开头（相对根目录）。

**client.yaml 多站点**（免输远端）：登记中心站点，命令用 `-s 站点名` 直连；
查找顺序 **当前目录 → filecenter.exe 所在目录（全局）**；
优先级 `--server/--token` > 显式 `-s` > 环境变量 > `default_site` > 唯一站点自动选中：

```yaml
default_site: main
site.main.server: "http://192.168.1.10:6266"
site.main.token:  "xxx"
site.lab.server: "http://192.168.1.20:6266"
site.lab.token:  "yyy"
```

```
filecenter pull -r /winrar .        # 走 default_site
filecenter ls /inbox -s lab         # 指定站点
filecenter mount -s main            # 挂载也支持站点名
```

```
filecenter ping                        # 测连通与口令
filecenter push <本地文件> /远端路径    # 上传
type a.zip | filecenter push - /a.zip  # stdin 管道上传
tar czf - ./dist | filecenter push - /builds/app.tgz
filecenter pull /远端路径 -o 本地文件   # 下载落盘
filecenter pull /configs/prod.yaml - | grep timeout   # stdout 管道
filecenter ls /dir [-l]                # 列目录
filecenter cat /file                   # 输出到 stdout
filecenter mkdir /dir [-p]
filecenter rm /path [-r]
filecenter mv /a /b [-f]
filecenter stat /path                  # 元信息 JSON
```

递归与增量：`push -r 本地目录 /远端目录`（自动 MKCOL）、`pull -r /远端目录 本地目录`；
默认按 大小+mtime 跳过未变文件，`-f` 强制覆盖。下载中断保留 `.part`，重跑自动续传。

**退出码**：0 成功 / 1 其他 / 2 认证失败 / 3 路径不存在 / 4 网络错误。
stdout 只输出数据，进度与错误走 stderr——管道纯净。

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
