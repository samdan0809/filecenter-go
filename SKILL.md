---
name: filecenter
description: 通过 filecenter CLI 读写局域网文件中心（上传、下载、列目录、挂载）。当任务涉及跨机器取文件/投放产物、用户提到文件中心/filecenter/局域网共享，或需要从共享目录读写数据时使用。操作体验等同本地文件系统。
version: 1.0.0
---

# filecenter 局域网文件中心

单二进制客户端，通过 WebDAV 访问中心节点。所有远端路径以 `/` 开头（相对服务端共享根目录）。

## 连接（先做这步）

优先级：`--server/--user/--token` 参数 > `-s 站点名`（client.yaml）> 环境变量。

```bash
# 方式 1：环境变量（推荐，后续命令零参数）
set FILECENTER_SERVER=http://192.168.1.10:6266    # Windows cmd
set FILECENTER_TOKEN=<口令>
# 普通账号再加：set FILECENTER_USER=<用户名>
# PowerShell: $env:FILECENTER_SERVER="http://..."; bash: export FILECENTER_SERVER=...

# 方式 2：client.yaml 站点（放在工作目录或 filecenter.exe 目录，AI 可自动发现）
#   default_site: main
#   site.main.server: "http://192.168.1.10:6266"
#   site.main.token:  "<口令>"
filecenter ping -s main

# 验证连通：
filecenter ping        # 输出"可达/认证有效"才可继续
```

若 ping 失败：退出码 2=口令错、4=网络不通。不要继续盲目重试，先向用户要地址/口令。

## 核心命令

```bash
filecenter ls [-l] /dir              # 列目录（-l 含大小/时间）
filecenter stat /path                # 元信息 JSON（size/mtime/is_dir）
filecenter cat /file                 # 读文件到 stdout
filecenter pull /remote <local|->    # 下载；- 走 stdout 管道；-r 递归目录
filecenter push <local|-> /remote    # 上传；- 读 stdin；-r 递归目录
filecenter mkdir /dir -p             # 建目录（-p 递归）
filecenter mv /a /b -f               # 移动/改名（-f 覆盖已存在）
filecenter rm /path -r               # 删除（-r 递归）
# 另有 filecenter gui -s main：可视化客户端（本地代理+浏览器，给人用；AI 无需调用）
```

注意：flag 可放位置参数前后，但建议统一放前面；远端路径必须 `/` 开头。

## 右键菜单（Windows）：发送到filecenter服务端

```bash
filecenter context add -s main [--remote /上传目录]          # 注册（当前用户，无需管理员）
filecenter context add --server http://IP:6266 --token T [--remote /upload] [--system]
filecenter context remove [--system]                          # 注销
filecenter context status [--system]                          # 查看注册状态与菜单命令
```

- 注册后，资源管理器里右键**文件或文件夹** →「发送到filecenter服务端」，即上传到 `<remote>/<原名称>`；文件夹递归上传并保留结构，支持多选（逐项上传）。
- `-s 站点` 时菜单只保存站点名，凭据继续从 client.yaml 读取（改口令无需重注册）；否则把 `--server/--user/--token` 写进注册表。
- `--system` 写 HKLM（所有用户，需管理员）；默认写 HKCU（当前用户）。
- 目标目录自动逐级创建（已存在则复用），无需先手工 `mkdir -p`。
- 菜单项调用隐藏子命令 `__send`；移动/删除 `filecenter.exe` 后需重新 `context add`；非 Windows 平台命令仅打印说明。

## 管道用法（AI 首选，避免落地临时文件）

```bash
# 直接推送生成物（bash）：
tar czf - ./dist | filecenter push - /builds/app.tgz
# PowerShell：
Get-Content data.json -Raw | filecenter push - /inbox/data.json

# 拉取并处理，不落盘：
filecenter cat /configs/prod.yaml | Select-String timeout
filecenter pull /data/report.csv - | ...

# 整目录同步（增量：大小+mtime 未变自动跳过；-f 强制）：
filecenter push -r ./site /www/site
filecenter pull -r /tools ./local-tools
```

## 脚本契约（重要）

- 退出码：`0` 成功 / `1` 其他错误 / `2` 认证失败 / `3` 路径不存在 / `4` 网络错误
- stdout 只有数据（ls/cat/stat/pull-到-管道）；进度与错误全走 stderr
- 上传是原子的：中断不会留下半截文件；下载中断留 `<名>.part`，重跑自动续传
- 大文件建议直接 `push/pull` 文件路径（流式），不要先 `cat` 进内存

## 常见任务配方

```bash
# 把产物投放到中心：
filecenter push -r -f ./build /builds/proj-$(date +%Y%m%d)

# 取回中心上最新的日志并搜索：
filecenter ls -l /logs | sort -k2 | tail -1        # 找最新
filecenter cat /logs/app.log | grep ERROR

# 跨机器传文件（A 推 B 拉）：
filecenter push report.pdf /share/report.pdf       # A 上
filecenter pull /share/report.pdf .                # B 上
```

## 故障排查

| 现象 | 处理 |
|---|---|
| ping 退出码 2 | 口令错或用户被删 → 向用户确认凭据 |
| 403 无权访问该共享目录 | 该账号无此目录权限 → 换管理员 token 或让用户加权限 |
| 只读用户 PUT 被拒 | 账号是 ro → 只能 pull/ls/cat |
| 找不到 filecenter.exe | 默认在 `E:\work\tool-go\filecenter\filecenter.exe`；其他机器拷贝该 exe 即可，无其他依赖 |
| 服务不可达 | 确认中心机 `filecenter serve -c config.yaml` 在跑、防火墙放行端口 |

## 服务端（仅当用户要求起服务/改配置时）

```bash
E:\work\tool-go\filecenter> filecenter.exe serve -c config.yaml
```

`config.yaml` 关键项：`listen`、`root`（或 `root.<别名>` 多目录）、`token`（管理员）、
`client_write: false`（整体只读）。用户库 `users.yaml` 由 WebUI 管理，勿手改格式。
详细文档见同目录 `README.md` 与 `docs/需求分析.md`。
