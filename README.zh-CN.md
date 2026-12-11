# unraid-cli

[English](README.md) · [项目契约](docs/SPEC.md) · [动作覆盖表](docs/COVERAGE.md)

[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)
[![Status: alpha](https://img.shields.io/badge/status-alpha-orange.svg)](docs/COVERAGE.md)

面向 **Unraid 7.4.1+** 的受限 Token 远程管理工具，写入操作带可核对的回执。

`unraid-cli` 由 NAS 本机服务和 Go CLI 组成。它提供按权限过滤的管理接口，让自动化程序
预检变更、只执行一次，并在连接断开后查清结果。目标是覆盖完整的 Unraid 管理面，
全部以 CLI/Agent 动作提供；WebUI 只作为行为参考，不是运行依赖。当前目录包含九个业务域的
40 个可执行动作；下面的矩阵跟踪同一范围内的 103 项能力。该矩阵是发布检查表，
不代表已经全覆盖；任何一项未完成前，不发布新的 tag、包或 Release。

## 功能与状态

状态说明：✅ 已完成 · 🚧 进行中 · 🗓 计划中 · ⬜ 未规划。“已完成”指已实现并有当前合成测试覆盖；真机证据单独记录在 [`docs/COVERAGE.md`](docs/COVERAGE.md)。

| 分类 | ✅ | 🚧 | 🗓 | ⬜ |
| --- | ---: | ---: | ---: | ---: |
| Platform | 12 | 1 | 4 | 2 |
| Storage | 4 | 0 | 7 | 0 |
| Shares | 4 | 1 | 5 | 0 |
| Docker | 3 | 0 | 7 | 0 |
| VM | 3 | 0 | 6 | 0 |
| Network | 3 | 0 | 6 | 0 |
| Identity | 3 | 0 | 6 | 0 |
| Software | 3 | 0 | 4 | 0 |
| Hardware | 3 | 0 | 6 | 0 |
| System | 5 | 0 | 5 | 0 |

<details>
<summary><b>完整能力矩阵（103 项）</b></summary>

### Platform

| 能力 | 状态 |
| --- | --- |
| Token 签发、轮换、撤销与标签 | ✅ 已完成 |
| 全局与逐域读写策略 | ✅ 已完成 |
| 动作目录与生成的 OpenAPI 3.0.3 | ✅ 已完成 |
| 短期预检计划 | ✅ 已完成 |
| 幂等派发与持久回执 | ✅ 已完成 |
| 进程重启后回查运行 | ✅ 已完成 |
| 制品上传、过期与权限复检下载 | ✅ 已完成 |
| 只写凭据引用 | ✅ 已完成 |
| TLS 监听与服务生命周期 | ✅ 已完成 |
| CLI 发现、预检、调用与回查 | ✅ 已完成 |
| 官方 GraphQL 版本探测与 `system.info.get` | ✅ 已完成 |
| 本地设置与 Token CLI 管理 | ✅ 已完成 |
| Release 资产与 Community Applications 上架 | 🗓 计划中 |
| 真机安装、读写与重启验收 | 🚧 进行中 |
| Unraid 7.4.1 VM 安装/升级/卸载验收 | 🗓 计划中 |
| GraphQL Mutation 与更广的官方 API 覆盖 | 🗓 计划中 |
| 崩溃核对与状态保留 | 🗓 计划中 |
| 可选 MCP 适配层 | ⬜ 未规划 |
| 声明式 Terraform/Ansible 集成 | ⬜ 未规划 |

### Storage

| 能力 | 状态 |
| --- | --- |
| 阵列状态读取 | ✅ 已完成 |
| 阵列启动与停止 | 🗓 计划中 |
| 磁盘槽位分配与移除 | 🗓 计划中 |
| 磁盘格式化与重建 | 🗓 计划中 |
| 奇偶校验启动、停止与状态 | ✅ 已完成 |
| 磁盘清单与 SMART 健康 | ✅ 已完成 |
| 存储池维护启动与停止 | ✅ 已完成 |
| 引导与配置备份 | 🗓 计划中 |
| Mover 启动与停止 | 🗓 计划中 |
| TRIM | 🗓 计划中 |
| 磁盘健康告警 | 🗓 计划中 |

### Shares

| 能力 | 状态 |
| --- | --- |
| 共享列表 | ✅ 已完成 |
| 共享配置读取与更新（备注/导出/安全/分配器） | ✅ 已完成 |
| 授权共享内文件浏览 | ✅ 已完成 |
| 文件读取、编辑、上传与下载 | 🗓 计划中 |
| 后台复制与传输任务 | 🗓 计划中 |
| 共享创建与删除 | 🗓 计划中 |
| 主/次存储与放置策略 | 🗓 计划中 |
| SMB 导出控制 | 🚧 进行中 |
| NFS 导出控制 | 🗓 计划中 |
| 逐用户共享访问更新 | ✅ 已完成 |

### Docker

| 能力 | 状态 |
| --- | --- |
| 容器 Inspect | ✅ 已完成 |
| 容器启动、停止与重启 | ✅ 已完成 |
| 批量生命周期与全有或全无授权 | ✅ 已完成 |
| 自动启动配置 | 🗓 计划中 |
| 模板编辑与容器重建 | 🗓 计划中 |
| 镜像更新 | 🗓 计划中 |
| 网络与存储配置 | 🗓 计划中 |
| CPU 绑定与限制 | 🗓 计划中 |
| 日志、统计与指标 | 🗓 计划中 |
| 容器内命令执行 | 🗓 计划中 |

### VM

| 能力 | 状态 |
| --- | --- |
| 虚拟机列表 | ✅ 已完成 |
| 虚拟机启动与停止 | ✅ 已完成 |
| 快照创建 | ✅ 已完成 |
| 快照列表、回滚与删除 | 🗓 计划中 |
| 虚拟机定义与克隆 | 🗓 计划中 |
| 硬件与磁盘编辑 | 🗓 计划中 |
| CPU 与热插拔设置 | 🗓 计划中 |
| 模板与驱动/介质管理 | 🗓 计划中 |
| 服务、控制台与指标 | 🗓 计划中 |

### Network

| 能力 | 状态 |
| --- | --- |
| 网卡列表 | ✅ 已完成 |
| 路由列表 | ✅ 已完成 |
| 主机设置读取与更新 | ✅ 已完成 |
| 地址与管理入口修改 | 🗓 计划中 |
| TLS 证书管理 | 🗓 计划中 |
| 代理配置 | 🗓 计划中 |
| SMB/NFS/FTP 服务控制 | 🗓 计划中 |
| VPN 与对等端配置 | 🗓 计划中 |
| 变更后可达性验证 | 🗓 计划中 |

### Identity

| 能力 | 状态 |
| --- | --- |
| 本机用户列表 | ✅ 已完成 |
| 逐用户共享访问更新 | ✅ 已完成 |
| 只写凭据输入与短期引用 | ✅ 已完成 |
| Unix 密码修改 | 🗓 计划中 |
| 官方 API Key 管理 | 🗓 计划中 |
| 首次设置 | 🗓 计划中 |
| 单点登录 | 🗓 计划中 |
| 账户接入与外部授权 | 🗓 计划中 |
| 许可与授权操作 | 🗓 计划中 |

### Software

| 能力 | 状态 |
| --- | --- |
| 已安装插件列表 | ✅ 已完成 |
| 从获批清单安装与卸载插件 | ✅ 已完成 |
| 插件更新 | 🗓 计划中 |
| Community Applications 目录与部署 | 🗓 计划中 |
| 系统更新检查 | ✅ 已完成 |
| 系统升级 | 🗓 计划中 |
| 系统回退 | 🗓 计划中 |

### Hardware

| 能力 | 状态 |
| --- | --- |
| 传感器 | ✅ 已完成 |
| USB 设备 | ✅ 已完成 |
| UPS 状态与不可用原因 | ✅ 已完成 |
| 硬件告警 | 🗓 计划中 |
| 进程清单 | 🗓 计划中 |
| CPU 调度与电源策略 | 🗓 计划中 |
| PCI 设备 | 🗓 计划中 |
| 驱动、VFIO 与 SR-IOV | 🗓 计划中 |
| 硬件报告 | 🗓 计划中 |

### System

| 能力 | 状态 |
| --- | --- |
| 主机信息 | ✅ 已完成 |
| 时钟读取与设置 | ✅ 已完成 |
| 通知列表与发送 | ✅ 已完成 |
| 诊断导出与受保护下载 | ✅ 已完成 |
| 宿主机命令执行与参数白名单 | ✅ 已完成 |
| 后台任务 | 🗓 计划中 |
| 日志访问 | 🗓 计划中 |
| 计划任务 | 🗓 计划中 |
| 通知投递确认 | 🗓 计划中 |
| 重启与关机 | 🗓 计划中 |

</details>

## 架构

Agent 是一个 HTTPS 控制面，前面连接两类后端。远程客户端不直接调用 Docker、
libvirt 或宿主机工具；每个请求都会经过授权、预检、后端版本绑定，并留下回执。

### Agent 拓扑

![unraid-cli agent 拓扑](docs/diagrams/06-unraid-agent-topology.svg)

### SNI 入口拓扑

公网 TLS 在 SNI 反向代理终止；WAF 是访问 Unraid 服务的唯一路径。可选隧道用于
没有 IPv6 的网络兜底。

![Unraid SNI 入口拓扑](docs/diagrams/07-unraid-sni-topology.svg)

## 环境要求

- Unraid **7.4.1 或更高版本**
- Linux **amd64**
- 从源码构建需要 Go **1.27**
- 远程访问需要 TLS 证书和私钥

## 安装

在完整能力矩阵完成之前，不发布新的插件包、tag 或 GitHub Release。当前开发版本从源码运行：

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
```

打包和发布以完整能力矩阵为前置条件（见
[`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md#release-gate)），不属于日常开发流程。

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

## 版本兼容矩阵

| `unraid-cli` | Unraid OS | WebGUI（`unraid/webgui`） | Unraid API | Agent OpenAPI | 状态 |
| --- | --- | --- | --- | --- | --- |
| `v0.1.0` | 7.4.1 | 7.4.1 | 4.37.12（`4.37.12+023a3ca0`） | 3.0.3，90 paths，40 actions | 开发基线；未发布 |

`v0.1.0` 基线在 7.4.1 主机上探测：`dynamix.unraid.net` 4.37.12、内核
6.18.64-Unraid、PHP 8.4.28。仅实测了 `AgentVersion` 与 `AgentSystemInfo`
两个 GraphQL 读操作；完整动作验收尚未完成。只有打 tag 的版本才会新增行。

来源：[Unraid 7.4.1 发布说明](https://docs.unraid.net/unraid-os/release-notes/7.4.1/)、
[`unraid/webgui` 7.4.1](https://github.com/unraid/webgui/releases/tag/7.4.1)。
