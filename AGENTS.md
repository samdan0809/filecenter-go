# filecenter

局域网文件中心（Go 单二进制，零依赖，WebDAV 底座）。

**AI 接入请先读 [SKILL.md](SKILL.md)**——客户端全部用法、退出码契约、管道配方、故障排查都在里面。

- 可执行文件：`filecenter.exe`（本目录，拷到任何机器即是完整客户端）
- 服务端配置：`config.yaml`；用户库：`users.yaml`（WebUI 管理）
- 客户端站点配置：`client.yaml`（多中心，`-s 站点名` 直连）
- 起服务：`filecenter.exe serve -c config.yaml`（或双击 run.bat）
- 开发回归：`go test ./...` 与 `bash scripts/e2e.sh`（改代码后必须两者全绿）
- 设计文档：`docs/需求分析.md`；完整说明：`README.md`

修改本项目代码时的约定：保持零第三方依赖（纯标准库）；任何路径处理改动必须过
`safefs` 逃逸用例集；新增子命令遵循 SKILL.md 里声明的 stdout/stderr 与退出码契约。
