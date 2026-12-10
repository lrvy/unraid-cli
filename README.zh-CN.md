# unraid-cli

[English](README.md) · [动作覆盖表](docs/COVERAGE.md) · [项目契约](docs/SPEC.md)

本项目提供 NAS 本机代理及远程 CLI，让自动化程序凭受限 Token 管理 Unraid，并通过持久回执核对变更结果。

## 功能与缺口

M1 和 M2a 实现九个业务域的 40 个动作；支持按权限发现接口、预检、幂等回执、制品传输及只写凭据引用。两个程序均为 **v0.1.0 开发版**，HTTP API 为 `/api/v2`，OpenAPI 为 3.0.3。**最低支持 Unraid 7.4.1+**；两个已注册的 GraphQL 读操作已按 7.4.1（官方 API `4.37.12`）验证，不构成对未来 OS/API 大版本的兼容承诺。v0.1 明确**不做向下兼容**：不承诺支持低于 7.4.1 的主机；旧 GraphQL API 与后端钉住之前生成的计划文件直接拒绝，不做迁移。尚未完成 NAS 上的插件端到端安装验证。尚无 CA 安装包、设置页、容器 exec、官方 API 集成、崩溃自动核对或过期数据自动清理。

默认使用本机适配器。`--adapters fake` 或 `UNRAID_ADAPTERS=fake` 选择内存模拟。新资源授权使用 `vm:UUID`、`disk:稳定标识`、`share:名称`、`plugin:标识` 及 `user:名称`；工作流输入只传标识本身。批量授权须包含用户及所有目标共享。插件安装和卸载只允许使用管理员通过 `--approved-plugin` 批准的本地清单。多共享配置提交依赖文件系统支持原子目录交换，不支持时拒绝分步替换。

## 与官方 CLI 的区别

官方 `unraid-api` 在 NAS 本机管理官方 API 服务。本 CLI 只连接自己的代理，由代理调用 Docker Engine 或宿主机接口。项目独立开发，不是 Unraid 官方产品。

## 本机安装、签发和撤销 Token

Linux 环境使用 Go 1.27 运行 `make build`。每个私有状态目录只供一个代理进程使用；文件系统须支持原子重命名与 fsync。以下命令初始化 `state/state.json`（全局默认仅读），创建新的私有 Token 文件，只把非秘密的记录 ID 写到标准输出。

```sh
TOKEN_ID=$(dist/unraid-agent --state-dir state token issue --out reader.token --label reader)
dist/unraid-agent --state-dir state
```

默认仅在回环地址提供 HTTP。远端使用前，在本机配置 `listen`、`tls_cert`、`tls_key` 并重启。策略配置在每次请求时重读。通过安全通道交付 Token 文件；撤销时执行 `dist/unraid-agent --state-dir state token revoke "$TOKEN_ID"`。轮换时先签发再撤销。请串行进行本地配置修改，并原子替换状态文件。

## 首条查询

在另一终端运行（限本机开发环境）：

```sh
agent=http://127.0.0.1:9443
cli() { dist/unraid-cli --server "$agent" --token-file reader.token --json "$@"; }
cli info
cli workflows
cli call system.info --action get --input '{}'
```

## 写入与回查

以下为合成 ID；实际执行前仅替换为获准操作的测试容器完整 ID。管理员需先将全局 `mode` 设为 `read_write`，按需限制各域并递增 `policy_version`。域设置只能收紧全局上限，不能突破全局仅读。Token 的 `actions` 和 `targets` 均参与授权；`null` 表示不限，空数组表示不授权。

```sh
id=$(printf '%064x' 1)
dist/unraid-agent --state-dir state token issue --out operator.token --label operator \
  --actions docker.inspect.get,docker.lifecycle.stop --targets "$id"
op() { dist/unraid-cli --server "$agent" --token-file operator.token --json "$@"; }
input=$(printf '{"target":"%s"}' "$id")
op workflow describe docker.lifecycle
op call docker.lifecycle --action stop --input "$input" --apply 2>request.id
op run lookup "$(cat request.id)"
```

未指定 `--apply` 时，CLI 不会为写动作发送 POST。指定后会自动预检，向标准错误输出请求 UUID，并将 JSON 结果写到标准输出。也可先 `plan` 再 `call ... --apply --plan ID`。断线后按原请求 ID 回查；HTTP 成功不等于全部目标成功，应逐项检查状态和读回证据。不要因 `pending`、`running` 或 `unknown` 就重新派发。

## 安全

远端连接使用可信证书和 HTTPS；`--insecure` 仅用于测试。优先使用 `--token-file`。制品下载重查原主体、目标权限和有效期。只写凭据保存在内存中，不进入日志或回执。请保护代理目录和 Docker 套接字。命令由本地 `exec_allowlist` 按绝对路径及完整参数数组精确匹配，限制超时和输出，不做 shell 展开；勿批准危险解释器，勿将口令放入 argv。过期制品仍占磁盘，需管理员清理。Docker 版本复查与执行并非一个原子操作，应避免外部同时变更目标。

## 开发与贡献

`make test` 执行 vet 与竞态测试；`make build` 构建两个程序；`make openapi` 导出完整离线契约；`make version` 显示版本。仅依赖标准库。新动作应同时提交目录定义、真实本地适配器、授权及读回证据测试，并区分模拟结果和真机结果。

## 许可与公开参考

MIT。独立实现，参考 [WebUI](https://github.com/unraid/webgui)、[官方 API](https://docs.unraid.net/API/)、[官方 CLI](https://docs.unraid.net/API/cli/) 及 [Unraid Management Agent](https://github.com/tinkerologie/unraid-management-agent) 的公开 Go 插件结构。
