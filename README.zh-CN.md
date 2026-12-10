# unraid-cli

[English](README.md) · [项目契约](docs/SPEC.md) · [动作覆盖表](docs/COVERAGE.md)

[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Release](https://img.shields.io/github/v/release/lrvy/unraid-cli?include_prereleases&label=release)](https://github.com/lrvy/unraid-cli/releases)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Status: alpha](https://img.shields.io/badge/status-alpha-orange.svg)](docs/COVERAGE.md)

面向 **Unraid 7.4.1+** 的受限 Token 远程管理工具，写入操作带可核对的回执。

`unraid-cli` 由 NAS 本机服务和 Go CLI 组成。它提供按权限过滤的管理接口，让自动化程序预检变更、只执行一次，并在连接断开后查清结果。当前目录包含九个业务域的 40 个动作。

## 功能与状态

状态说明：✅ 已完成 · 🚧 进行中 · 🗓 计划中 · ⬜ 未规划。
“已完成”指已实现并有当前合成测试覆盖；真机证据单独记录在 [`docs/COVERAGE.md`](docs/COVERAGE.md)。

| 分类 | 细节 | 状态 |
| --- | --- | --- |
| 控制面 | Token 鉴权、全局/域策略、动作目录、OpenAPI 3.0.3 | ✅ |
| 持久执行 | 短期计划、幂等键、逐目标回执、重启后查询 | ✅ |
| 存储 | 阵列状态、磁盘/SMART、奇偶校验、存储池维护 | ✅ |
| 共享 | 列表、配置、文件浏览、访问权限更新 | ✅ |
| Docker | Inspect、启动、停止、重启 | ✅ |
| 虚拟机 | 列表、启动、停止、快照 | ✅ |
| 网络 | 网卡、路由、主机设置 | ✅ |
| 身份 | 用户、共享访问、只写凭据引用 | ✅ |
| 软件 | 插件清单/安装/卸载、系统更新检查 | ✅ |
| 硬件 | 传感器、USB、UPS | ✅ |
| 系统 | 主机信息、时间、通知、诊断、宿主机命令 | ✅ |
| 本机后端 | Docker、libvirt、mdcmd、emhttp 和本机工具适配器 | ✅ |
| 官方 GraphQL 读路径 | 7.4.1 版本探测与 `system.info.get` | ✅ |
| 插件打包 | `.txz`、`.plg`、CA 模板、SHA-256、安装/升级/卸载测试 | ✅ |
| 插件发布资产 | 带版本号的安装包和校验清单已发布到 Releases | ✅ |
| TLS 与服务生命周期 | 远程 TLS 监听、rc 脚本、配置文件 | ✅ |
| CA 上架 | Community Applications 提交与商店审核 | 🗓 |
| 真机验收 | 真实 7.4.1 主机安装、关键读写、重启核对 | 🚧 |
| 7.4.1 VM 验收 | QEMU/USB trial 安装、升级、卸载 | 🗓 |
| GraphQL 写路径 | Mutation 与更广的官方 API 覆盖 | 🗓 |
| 设置页 | 策略与 Token 管理的本地 WebUI | 🗓 |
| 外部交接 | 待处理/拒绝/已确认的外部投递流程 | 🗓 |
| 崩溃核对与保留 | 过期状态自动核对与清理 | 🗓 |
| 容器内命令执行 | 容器内非交互命令执行 | ⬜ |
| MCP 适配层 | 基于同一目录的可选 MCP 接口 | ⬜ |
| 声明式 IaC | Terraform/Ansible 风格的目标状态管理 | ⬜ |

## 环境要求

- Unraid **7.4.1 或更高版本**
- Linux **amd64**
- 从源码构建需要 Go **1.27**
- 远程访问需要 TLS 证书和私钥

## 安装

### 插件

构建发布包：

```sh
make package
```

在 **Plugins → Install Plugin** 中安装 `dist/unraid-cli.plg`，或直接从已发布地址安装：

```text
https://raw.githubusercontent.com/lrvy/unraid-cli/main/packaging/unraid-cli.plg
```

插件会把服务安装到 `/usr/local/sbin/unraid-agent`，配置放在 `/boot/config/plugins/unraid-cli/`，私有状态放在 `/mnt/user/appdata/unraid-cli/state/`。

### 从源码构建

```sh
git clone https://github.com/lrvy/unraid-cli.git
cd unraid-cli
make build
```

输出：

- `dist/unraid-agent`：NAS 服务和本地 Token 管理
- `dist/unraid-cli`：远程客户端

## 快速开始

创建只读 Token 并启动服务：

```sh
dist/unraid-agent --state-dir state token issue \
  --out reader.token --label reader
dist/unraid-agent --state-dir state
```

查询：

```sh
agent=http://127.0.0.1:9443
cli() { dist/unraid-cli --server "$agent" --token-file reader.token --json "$@"; }

cli info
cli workflows
cli call system.info --action get --input '{}'
```

创建受限写 Token，并停止一个可丢弃的容器：

```sh
id=$(printf '%064x' 1)

dist/unraid-agent --state-dir state token issue \
  --out operator.token --label operator \
  --actions docker.inspect.get,docker.lifecycle.stop \
  --targets "$id"

op() { dist/unraid-cli --server "$agent" --token-file operator.token --json "$@"; }
input=$(printf '{"target":"%s"}' "$id")

op call docker.lifecycle --action stop --input "$input" --apply 2>request.id
op run lookup "$(cat request.id)"
```

`--apply` 会把请求 ID 写到标准错误，把 JSON 回执写到标准输出。重试时复用同一个请求 ID，会返回已有回执，而不是再次派发。

## 配置

插件配置位于 `/boot/config/plugins/unraid-cli/unraid-cli.cfg`：

| 配置项 | 默认值 | 用途 |
| --- | --- | --- |
| `SERVICE` | `enable` | 设为 `disable` 可停止随启动运行。 |
| `STATE_DIR` | `/mnt/user/appdata/unraid-cli/state` | 私有状态目录。 |
| `LISTEN` | `127.0.0.1:9443` | HTTP 监听地址；远程地址必须配置 TLS。 |
| `TLS_CERT` | 空 | PEM 证书路径。 |
| `TLS_KEY` | 空 | PEM 私钥路径。 |

修改后执行 `/etc/rc.d/rc.unraid-cli restart`。日志在 `/var/log/unraid-cli.log`。

## 文档

| 文档 | 内容 |
| --- | --- |
| [`docs/SPEC.md`](docs/SPEC.md) | 产品契约与验收标准 |
| [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) | 分层、后端与设计边界 |
| [`docs/COVERAGE.md`](docs/COVERAGE.md) | 逐动作测试状态与证据 |
| [`docs/RELATED.md`](docs/RELATED.md) | 先前方案评审与设计边界 |

## 开发

```sh
make test          # go vet + go test -race
make build         # 构建两个程序
make openapi       # 生成 OpenAPI 文档
make package       # 构建插件和 CLI 发布包
make package-test  # 验证安装、升级和卸载
```

项目布局：

```text
cmd/unraid-agent/      NAS 服务和本地 Token 命令
cmd/unraid-cli/        远程客户端
internal/catalog/      动作定义与 OpenAPI
internal/server/       HTTP API、计划、回执和制品
internal/adapters/     本机与合成后端
internal/backends/     GraphQL 与本机后端选择
packaging/             .plg、服务脚本与 CA 元数据
scripts/               打包与离线安装测试
```

Go 核心只依赖标准库。测试使用合成的 Docker 和文件系统后端，不写入宿主机。

## 贡献

开发环境、测试命令和 PR 清单见 [`CONTRIBUTING.md`](CONTRIBUTING.md)。安全问题按 [`SECURITY.md`](SECURITY.md) 处理。

## 许可

MIT，见 [`LICENSE`](LICENSE)。
