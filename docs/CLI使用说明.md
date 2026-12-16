# filecenter 命令行使用说明（客户端详解）

> 本文是 [README](../README.md) 的命令行深入版：每个子命令的完整参数表、行为细节与多 shell 示例。
> 服务端配置见 README；AI 接入见 [SKILL.md](../SKILL.md)。

所有客户端命令共享同一套**通用连接参数**与**输出/退出码契约**，先看这两节，再看具体命令。

## 1. 通用连接参数

优先级：**命令行参数 > 显式 `-s` 站点 > 环境变量 > `default_site` > 唯一站点自动选中**。

| 参数 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `--server` | string | 空（可用 `FILECENTER_SERVER`） | 中心地址，如 `http://192.168.1.10:6266` |
| `--token` | string | 空（可用 `FILECENTER_TOKEN`） | 访问口令；管理员 token 或普通账号密码 |
| `--user` | string | 空（可用 `FILECENTER_USER`） | 用户名。留空 = 口令即管理员 token；填了 = 用普通账号认证 |
| `-s` | string | 空（client.yaml 的 `default_site`） | 站点名，从 client.yaml 读取该站点的 server/user/token |

**client.yaml**（免输远端；查找顺序：当前目录 → filecenter.exe 所在目录）：

```yaml
default_site: main
site.main.server: "http://192.168.1.10:6266"
site.main.token:  "xxx"
# site.main.user: "zhangsan"     # 普通账号时填
site.lab.server: "http://192.168.1.20:6266"
site.lab.token:  "yyy"
```

## 2. 通用输出与退出码契约

| 约定 | 说明 |
|---|---|
| stdout | **只有数据**：`ls`/`cat`/`stat`/`pull → -` 的输出，可安全接管道 |
| stderr | 进度条、"跳过(未变)"提示、错误信息，不污染数据流 |
| 退出码 `0` | 成功 |
| 退出码 `1` | 其他错误（参数错、站点不存在等） |
| 退出码 `2` | 认证失败（口令错 / 用户被删）——重试无用，先核对凭据 |
| 退出码 `3` | 远端路径不存在 |
| 退出码 `4` | 网络错误（连不上 / 超时）——中心可能没开机 |

路径规则：远端路径一律以 `/` 开头（相对共享根）；多共享目录模式首段是别名（`/soft/...`）。
flag 位置灵活（可放在位置参数前后），推荐统一放前。

## 3. ping — 连通性与认证自检

```
filecenter ping [-s 站点] [--server URL] [--user 名] [--token 口令]
```

无专属参数。输出示例：

```
服务器 http://127.0.0.1:6266: 可达, 认证 有效
```

自动区分故障：网络不通 → 退出码 4；口令/账号错 → 2。脚本开头先跑它。

## 4. ls — 列目录

```
filecenter ls [-l] <远端目录>     # 目录省略时默认 /
```

| 参数 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `-l` | bool | false | 长格式：`类型 大小 修改时间 名称` 四列；不带则每行仅名称（目录带 `/` 后缀） |

```
> filecenter ls -l /inbox
dir        -      2026-12-07 14:22:01    sub/
file   3.2 MB     2026-12-07 13:10:44    report.pdf
```

## 5. stat — 单路径元信息（JSON）

```
filecenter stat <远端路径>
```

无专属参数。输出可直接 `ConvertFrom-Json` / `jq` 解析：

```json
{
  "exists": true,
  "is_dir": false,
  "mtime": "2026-12-07T07:23:44Z",
  "name": "1.txt",
  "path": "/1.txt",
  "size": 0
}
```

不存在时退出码 3，stdout 无输出（适合 `if filecenter stat /x >/dev/null 2>&1` 判断存在性）。

## 6. cat — 读文件到 stdout

```
filecenter cat <远端文件>
```

无专属参数；等价 `pull <远端> -`（静默）。只支持文件，目录会报错。

```powershell
filecenter cat /configs/app.yaml | Select-String timeout
```

## 7. push — 上传

```
filecenter push [-r] [-f] [-q] <本地文件|-> <远端路径>
```

| 参数 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `-r` | bool | false | 递归上传整个目录：逐层自动 `mkdir -p` 建远端目录，跳过隐藏临时文件 |
| `-f` | bool | false | **强制上传**：跳过"大小+mtime 未变则跳过"的增量判断，未变文件也重传覆盖 |
| `-q` | bool | false | **静默**：不输出"上传/跳过"进度（本来就走 stderr，主要供脚本刷屏场景关闭） |

行为细节：

| 写法 | 效果 |
|---|---|
| `push a.zip /inbox/a.zip` | 上传为指定远端名 |
| `push a.zip /inbox/` | 远端以 `/` 结尾 → 自动拼本地文件名 `/inbox/a.zip` |
| `push - /inbox/x.txt` | 从 **stdin** 读内容（无长度时自动 chunked 分块传输） |
| `push -r ./site /www/site` | `./site` 整棵树 → `/www/site/...`（**内容放进目标目录**，不是 `/www/site/site`） |
| 远端同名已存在 | 大小+mtime 一致 → 跳过并提示；不同 → 原子覆盖 |
| 并发同名上传 | 服务端原子替换，后完成者赢，任何时刻文件都是完整的 |

```bash
# bash / Git Bash：打包直传不落地
tar czf - ./dist | filecenter push -q - /builds/app-$(date +%F).tgz
```

```powershell
# PowerShell
Get-Content report.json -Raw | filecenter push - /inbox/report.json
filecenter push -r -f .\dist \builds\app          # 强制重推整个目录
```

## 8. pull — 下载

```
filecenter pull [-r] [-f] [-q] [-o 本地路径] <远端路径> [本地|->]
```

| 参数 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `-r` | bool | false | 递归下载远端目录。**内容直接放进目标目录**（rclone 风格）；目标写 `.` 或不写时落到 `./<目录名>` |
| `-f` | bool | false | 强制重下：本地已有同名且大小一致时也不跳过 |
| `-q` | bool | false | 静默：关闭"下载/续传/跳过"进度提示 |
| `-o` | string | 空 | 本地目标路径，等价位置参数（两者都给时 `-o` 优先） |

行为细节：

| 写法 | 效果 |
|---|---|
| `pull /a.zip .` | → `./a.zip`（已存在且未变 → 跳过） |
| `pull /a.zip D:\tmp\x.zip` | 指定本地名 |
| `pull /a.zip -` | 内容写 stdout，可接管道 |
| `pull /tools ./mytools`（不带 -r） | 远端是目录 → 报错并提示加 `-r` |
| `pull -r /tools ./mytools` | → `mytools/` 内平铺 `/tools` 的内容 |
| 下载中断 | 保留 `<名>.part`，重跑同一命令**自动断点续传**（Range），完成后原子改名 |
| 远端是文件但带了 `-r` | 按普通文件下载，不报错 |

```bash
filecenter pull /data/db.tgz - | sha256sum
filecenter pull -s lab /configs/prod.yaml - | grep timeout
```

## 9. mkdir / rm / mv — 目录结构操作

### mkdir

```
filecenter mkdir [-p] <远端目录>
```

| 参数 | 说明 |
|---|---|
| `-p` | 逐级创建所有父目录（服务端 MKCOL 不递归，客户端自动拆段逐个建；已存在的层级按成功处理） |

### rm

```
filecenter rm [-r] <远端路径>
```

| 参数 | 说明 |
|---|---|
| `-r` | 允许删除非空目录（递归）。不带时目录非空会报 409；且需服务端 `delete_recursive: true`（默认开） |

多共享目录模式下**别名层本身不可删除**（405），只能删里面的内容。

### mv（移动/改名）

```
filecenter mv [-f] <远端A> <远端B>
```

| 参数 | 说明 |
|---|---|
| `-f` | 目标已存在时覆盖（发 `Overwrite: T`）。不带 `-f` 且目标存在 → 报错 412 |

其他约束：目标父目录必须已存在（不自动建）；多目录模式下不允许跨别名目录移动（409）。

## 10. mount / unmount / mounts — 映射为本地盘

```
filecenter mount [--drive Z] [--fix] [--persist]   + 通用连接参数
filecenter unmount <盘符> | --all
filecenter mounts
```

| 参数 | 命令 | 说明 |
|---|---|---|
| `--drive` | mount | 指定盘符（`Z` 或 `Z:`）；不填自动从 Z: 往回挑空闲盘符 |
| `--fix` | mount | 自动修复 Windows 映射 WebDAV 三个已知坑（WebClient 服务 / UseBasicAuth 注册表 / 50MB 单文件上限），**需管理员权限**；不加只检测并打印手工命令 |
| `--persist` | mount | 写入持久化标志，登录后自动重连 |
| `--all` | unmount | 卸载全部由本工具创建的映射（按远程路径识别，不误删你其他网络盘） |

挂载后资源管理器直接拖拽；但大文件慢于 CLI、个别软件锁文件行为异常——重负载用 push/pull。
详见 README「一键挂载」排障表。

## 11. context — 注册/注销右键菜单（Windows）

```
filecenter context add    [-s 站点|--server URL --user U --token T] [--remote /上传目录] [--system]
filecenter context remove [--system]
filecenter context status [--system]
```

| 参数 | 命令 | 说明 |
|---|---|---|
| `-s/--server/--user/--token` | add | 通用连接参数（见 §1），用于确定上传目标中心 |
| `--remote` | add | 上传目标目录，默认 `/upload`；必须是 `/` 开头的远端路径 |
| `--system` | 全部 | 写 HKLM（所有用户，需管理员）；默认 HKCU（当前用户） |

注册后在资源管理器中右键**文件或文件夹** →「发送到filecenter服务端」，即上传到
`<remote>/<原名称>`：文件直接落盘，文件夹递归并保留目录结构，多选逐项处理。

实现细节（一般无需手工调用）：菜单项执行
`filecenter.exe __send --alert [-s 站点 | --server ... --token ...] --remote /upload "%1"`。
`-s` 方式只把站点名写进注册表，口令仍从 client.yaml 读取；显式 `--server` 方式会把连接参数
一起写入注册表。发送前自动逐级创建目标目录（已存在则复用），无需事先 `mkdir -p`。
移动 exe 后重新 `context add`。

## 12. 组合示例

```bash
# 发布流水线：构建 → 推中心 → 通知校验
tar czf - ./dist | filecenter push -q - /builds/app-latest.tgz || exit $?
filecenter stat /builds/app-latest.tgz | jq .size

# 目标机定时更新（cron / 任务计划）
filecenter pull -s main /builds/app-latest.tgz /tmp/app.tgz \
  && tar xzf /tmp/app.tgz -C /opt/app

# 找中心上最新的日志并搜索错误
filecenter ls -l /logs | sort -k3 | tail -1     # 看时间列
filecenter cat /logs/app.log | grep -c ERROR
```
