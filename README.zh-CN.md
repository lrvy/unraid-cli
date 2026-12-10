# unraid-cli

[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Status: alpha](https://img.shields.io/badge/status-alpha-orange.svg)](docs/COVERAGE.md)

面向 **Unraid 7.4.1+** 的受限 Token 远程管理工具，写入操作带可核对的回执。

`unraid-cli` 由 NAS 本机服务和 Go CLI 组成。它提供按权限过滤的管理接口，让自动化程序预检变更、只执行一次，并在连接断开后查清结果。

## 功能

- **九个业务域、40 个动作**：存储、共享、Docker、虚拟机、网络、身份、软件、硬件和系统。
- **受限 Token**：每次请求都检查动作、目标、域和全局策略。
- **计划与回执**：写入绑定短期计划；每个目标返回 `succeeded`、`failed`、`partial` 或 `unknown`，并附读回证据。
- **持久记录**：请求 ID 和回执在进程重启后仍可查询。
- **按权限发现**：`GET /api/v2/info`、`/domains`、`/workflows` 和 OpenAPI 3.0.3 只暴露当前 Token 可用的能力。
- **本机执行**：服务调用 Docker Engine、libvirt、原生工具和官方 Unraid GraphQL API；客户端不会拿到宿主机凭据。
- **单个静态程序**：NAS 上不需要 Node、Python 或包管理器。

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
