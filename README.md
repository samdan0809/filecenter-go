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

## 客户端命令详解

所有客户端命令（`ping/push/pull/ls/cat/mkdir/rm/mv/stat/mount`）共享同一套连接参数与契约。
`filecenter help` 随时查看速查表。

### 连接参数

三种方式任选，优先级：**命令行参数 > 显式 `-s` 站点 > 环境变量 > `default_site` > 唯一站点自动选中**。

```
--server http://192.168.1.10:6266   中心地址（或 FILECENTER_SERVER）
--user   <用户名>                   普通账号（或 FILECENTER_USER）；留空 = 口令即管理员 token
--token  <口令/密码>                （或 FILECENTER_TOKEN）
-s       <站点名>                   使用 client.yaml 中登记的站点
```

**client.yaml 多站点**（免输远端）：查找顺序 **当前目录 → filecenter.exe 所在目录（全局）**：

```yaml
default_site: main
site.main.server: "http://192.168.1.10:6266"
site.main.token:  "xxx"
# site.main.user: "zhangsan"     # 普通账号时填
site.lab.server: "http://192.168.1.20:6266"
site.lab.token:  "yyy"
```

配好之后日常命令就是 `filecenter ls /`、`filecenter pull /a.zip .`，跨中心用 `-s lab`。

> 路径规则：远端路径一律以 `/` 开头（相对共享根）；多目录模式首段是别名（`/soft/...`）。
> flag 位置灵活（前后都行），但建议统一放前。

### ping — 连通性与认证自检

```
filecenter ping
服务器 http://127.0.0.1:6266: 可达, 认证 有效
```

区分三种故障：网络不通（退出码 4）、认证失败（2）、正常（0）。脚本里做前置检查首选它。

### ls / stat / cat — 查看

```
filecenter ls /                    # 仅名称，目录带 / 后缀
filecenter ls -l /inbox            # 类型 | 大小 | 修改时间 | 名称
filecenter stat /a.zip             # 元信息 JSON：{"exists","is_dir","size","mtime","name","path"}
filecenter cat /configs/app.yaml   # 文件内容直接到 stdout（等价 pull /path -）
```

`stat` 的 JSON 适合配合脚本解析；路径不存在时退出码 3 且 stdout 无输出。

### push — 上传

```
filecenter push <本地文件> <远端路径> [-r] [-f] [-q]
```

| 形式 | 行为 |
|---|---|
| `push a.zip /inbox/a.zip` | 上传为指定文件名 |
| `push a.zip /inbox/` | 远端以 `/` 结尾 → 自动拼本地文件名 |
| `push - /inbox/stdin.txt` | 从 **stdin** 读内容上传（无长度时自动 chunked 传输） |
| `push -r ./site /www/site` | 递归上传整个目录（自动逐层 MKCOL） |
| `-f` | 强制覆盖，跳过增量判断 |
| `-q` | 静默（进度本来就走 stderr，管道安全） |

**同名文件语义**：客户端先查远端，**大小+mtime 未变 → 跳过**（增量）；有差异 → 上传覆盖；
服务端对 PUT 无条件原子覆盖（临时文件+改名，不会出现半截文件），并发同名 = 后完成者赢。

管道示例：

```bash
# bash / Git Bash：打包直传，不落地
tar czf - ./dist | filecenter push - /builds/app-$(date +%F).tgz
```

```powershell
# PowerShell
Get-Content report.json -Raw | filecenter push - /inbox/report.json
cmd /c "type big.zip | filecenter push - /inbox/big.zip"   # 大文件建议走文件参数而非管道
```

### pull — 下载

```
filecenter pull <远端路径> [<本地>|-] [-o 本地] [-r] [-f] [-q]
```

| 形式 | 行为 |
|---|---|
| `pull /a.zip .` | 下载到当前目录（目标已有同名且未变 → 跳过） |
| `pull /a.zip D:\tmp\x.zip` | 指定本地文件名 |
| `pull /a.zip -` 或 `pull /a.zip -o x.zip` | `-` 输出到 stdout / `-o` 等价位置参数 |
| `pull -r /tools ./mytools` | 递归下载目录（内容直接放入目标目录，rclone 风格；目标为 `.` 时落到 `./tools`） |
| `-f` | 强制重下 |

**断点续传**：下载中断保留 `<名>.part`，重跑同一命令自动续传；完成后原子改名为正式文件。
目录不带 `-r` 会报错提示；`-r` 且远端是文件时按普通文件处理。

```bash
filecenter cat /logs/app.log | grep ERROR          # 不落盘搜索日志
filecenter pull /data/db.tgz - | sha256sum         # 校验
```

### mkdir / rm / mv — 修改

```
filecenter mkdir /inbox/2026-12 -p     # -p 逐级创建（服务端不支持递归 MKCOL，客户端自动拆段）
filecenter rm /old.txt                 # 文件直接删
filecenter rm /olddir -r               # 目录需 -r（且服务端 delete_recursive 允许）
filecenter mv /a.txt /b.txt            # 改名/移动（限同一共享目录内，跨目录 409）
filecenter mv /tmp.xlsx /f/x.xlsx -f   # -f 覆盖已存在目标（Overwrite:T）
```

注意 `mv` 语义是"移动或改名"：目标父目录必须已存在；覆盖已存在目标必须显式 `-f`（否则 412）。

### mount / unmount / mounts — 映射盘

见下文「一键挂载（Windows）」，同样接受连接参数与 `-s 站点名`。

### 脚本契约（写自动化必读）

- **退出码**：`0` 成功 / `1` 其他错误 / `2` 认证失败 / `3` 路径不存在 / `4` 网络错误
- **stdout 只有数据**（ls/cat/stat/pull→-）；进度条、跳过提示、错误信息全在 stderr
- 所有操作对**服务端锁死规则**透明：越界路径一律报错，不存在"本地特殊处理"
- 批量幂等示例：

```bash
filecenter push -r -q ./dist /builds/app || { echo "push 失败"; exit 1; }
filecenter stat /builds/app/index.html >/dev/null && echo 已发布
```

### 完整示例：CI 发布产物 + 另一台机器自动更新

```bash
# 构建机（A）
tar czf - ./dist | filecenter push --server http://192.168.1.10:6266 --token $FC_TOKEN - /builds/app-latest.tgz

# 目标机（B，定时任务）
filecenter pull -s main /builds/app-latest.tgz /tmp/app.tgz && tar xzf /tmp/app.tgz -C /opt/app
```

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
