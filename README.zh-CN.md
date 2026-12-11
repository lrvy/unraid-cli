# unraid-cli

[English](README.md) · [项目契约](docs/SPEC.md) · [动作覆盖表](docs/COVERAGE.md)

[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

面向 **Unraid 7.4.1+** 的受限 Token 远程管理工具。

`unraid-cli` 是 Go CLI 和 NAS 本机服务。动作按权限过滤，经过预检、单次派发并记录持久回执；
不依赖 WebUI。CLI 按令牌权限发现九个业务域中的可用动作。

## 功能与状态

[逐项验收表](docs/ACCEPTANCE.md)覆盖存储、共享、Docker、虚拟机、网络、身份、软件、硬件和系统管理九个域。每一行都列出原生实现和已运行的测试。

Unraid 7.4.1 开发客机已验证插件安装升级、按权限过滤的 TLS 查询、官方 API 密钥、启动盘备份和中断请求回查。依赖阵列的操作、最终发行构建和 Community Applications 上架仍待验收。[覆盖说明](docs/COVERAGE.md)

<details>
<summary>初始开发里程碑（103 项能力）</summary>

状态：✅ 已完成 · 🚧 进行中 · 🗓 计划中 · ⬜ 未规划。状态以当前代码树为准；剩余的计划项在 300 动作目录中尚无对应动作。逐动作的实现与验收证据见[验收表](docs/ACCEPTANCE.md)。

| 分类 | ✅ | 🚧 | 🗓 | ⬜ |
| --- | ---: | ---: | ---: | ---: |
| Platform | 15 | 2 | 0 | 2 |
| Storage | 11 | 0 | 0 | 0 |
| Shares | 10 | 0 | 0 | 0 |
| Docker | 10 | 0 | 0 | 0 |
| VM | 9 | 0 | 0 | 0 |
| Network | 9 | 0 | 0 | 0 |
| Identity | 9 | 0 | 0 | 0 |
| Software | 7 | 0 | 0 | 0 |
| Hardware | 8 | 0 | 1 | 0 |
| System | 10 | 0 | 0 | 0 |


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
| Release 资产与 Community Applications 上架 | 🚧 进行中 |
| 真机安装、读写与重启验收 | 🚧 进行中 |
| Unraid 7.4.1 VM 安装/升级/卸载验收 | ✅ 已完成 |
| GraphQL Mutation 与更广的官方 API 覆盖 | ✅ 已完成 |
| 崩溃核对与状态保留 | ✅ 已完成 |
| 可选 MCP 适配层 | ⬜ 未规划 |
| 声明式 Terraform/Ansible 集成 | ⬜ 未规划 |

### Storage

| 能力 | 状态 |
| --- | --- |
| 阵列状态读取 | ✅ 已完成 |
| 阵列启动与停止 | ✅ 已完成 |
| 磁盘槽位分配与移除 | ✅ 已完成 |
| 磁盘格式化与重建 | ✅ 已完成 |
| 奇偶校验启动、停止与状态 | ✅ 已完成 |
| 磁盘清单与 SMART 健康 | ✅ 已完成 |
| 存储池维护启动与停止 | ✅ 已完成 |
| 引导与配置备份 | ✅ 已完成 |
| Mover 启动与停止 | ✅ 已完成 |
| TRIM | ✅ 已完成 |
| 磁盘健康告警 | ✅ 已完成 |

### Shares

| 能力 | 状态 |
| --- | --- |
| 共享列表 | ✅ 已完成 |
| 共享配置读取与更新（备注/导出/安全/分配器） | ✅ 已完成 |
| 授权共享内文件浏览 | ✅ 已完成 |
| 文件读取、编辑、上传与下载 | ✅ 已完成 |
| 后台复制与传输任务 | ✅ 已完成 |
| 共享创建与删除 | ✅ 已完成 |
| 主/次存储与放置策略 | ✅ 已完成 |
| SMB 导出控制 | ✅ 已完成 |
| NFS 导出控制 | ✅ 已完成 |
| 逐用户共享访问更新 | ✅ 已完成 |

### Docker

| 能力 | 状态 |
| --- | --- |
| 容器 Inspect | ✅ 已完成 |
| 容器启动、停止与重启 | ✅ 已完成 |
| 批量生命周期与全有或全无授权 | ✅ 已完成 |
| 自动启动配置 | ✅ 已完成 |
| 模板编辑与容器重建 | ✅ 已完成 |
| 镜像更新 | ✅ 已完成 |
| 网络与存储配置 | ✅ 已完成 |
| CPU 绑定与限制 | ✅ 已完成 |
| 日志、统计与指标 | ✅ 已完成 |
| 容器内命令执行 | ✅ 已完成 |

### VM

| 能力 | 状态 |
| --- | --- |
| 虚拟机列表 | ✅ 已完成 |
| 虚拟机启动与停止 | ✅ 已完成 |
| 快照创建 | ✅ 已完成 |
| 快照列表、回滚与删除 | ✅ 已完成 |
| 虚拟机定义与克隆 | ✅ 已完成 |
| 硬件与磁盘编辑 | ✅ 已完成 |
| CPU 与热插拔设置 | ✅ 已完成 |
| 模板与驱动/介质管理 | ✅ 已完成 |
| 服务、控制台与指标 | ✅ 已完成 |

### Network

| 能力 | 状态 |
| --- | --- |
| 网卡列表 | ✅ 已完成 |
| 路由列表 | ✅ 已完成 |
| 主机设置读取与更新 | ✅ 已完成 |
| 地址与管理入口修改 | ✅ 已完成 |
| TLS 证书管理 | ✅ 已完成 |
| 代理配置 | ✅ 已完成 |
| SMB/NFS/FTP 服务控制 | ✅ 已完成 |
| VPN 与对等端配置 | ✅ 已完成 |
| 变更后可达性验证 | ✅ 已完成 |

### Identity

| 能力 | 状态 |
| --- | --- |
| 本机用户列表 | ✅ 已完成 |
| 逐用户共享访问更新 | ✅ 已完成 |
| 只写凭据输入与短期引用 | ✅ 已完成 |
| Unix 密码修改 | ✅ 已完成 |
| 官方 API Key 管理 | ✅ 已完成 |
| 首次设置 | ✅ 已完成 |
| 单点登录 | ✅ 已完成 |
| 账户接入与外部授权 | ✅ 已完成 |
| 许可与授权操作 | ✅ 已完成 |

### Software

| 能力 | 状态 |
| --- | --- |
| 已安装插件列表 | ✅ 已完成 |
| 从获批清单安装与卸载插件 | ✅ 已完成 |
| 插件更新 | ✅ 已完成 |
| Community Applications 目录与部署 | ✅ 已完成 |
| 系统更新检查 | ✅ 已完成 |
| 系统升级 | ✅ 已完成 |
| 系统回退 | ✅ 已完成 |

### Hardware

| 能力 | 状态 |
| --- | --- |
| 传感器 | ✅ 已完成 |
| USB 设备 | ✅ 已完成 |
| UPS 状态与不可用原因 | ✅ 已完成 |
| 硬件告警 | 🗓 计划中 |
| 进程清单 | ✅ 已完成 |
| CPU 调度与电源策略 | ✅ 已完成 |
| PCI 设备 | ✅ 已完成 |
| 驱动、VFIO 与 SR-IOV | ✅ 已完成 |
| 硬件报告 | ✅ 已完成 |

### System

| 能力 | 状态 |
| --- | --- |
| 主机信息 | ✅ 已完成 |
| 时钟读取与设置 | ✅ 已完成 |
| 通知列表与发送 | ✅ 已完成 |
| 诊断导出与受保护下载 | ✅ 已完成 |
| 宿主机命令执行与参数白名单 | ✅ 已完成 |
| 后台任务 | ✅ 已完成 |
| 日志访问 | ✅ 已完成 |
| 计划任务 | ✅ 已完成 |
| 通知投递确认 | ✅ 已完成 |
| 重启与关机 | ✅ 已完成 |

</details>

## 架构

Agent 是一个 HTTPS 控制面。客户端不直接调用 Docker、libvirt 或宿主机工具；
请求会经过授权、预检、后端绑定，并留下回执。

### Agent 拓扑

![unraid-cli agent 拓扑](docs/diagrams/06-unraid-agent-topology.svg)

### 可选的 SNI 入口拓扑

图中展示了使用 TLS 代理、WAF 和可选隧道的远程部署。开发客机使用回环端点。

![Unraid SNI 入口拓扑](docs/diagrams/07-unraid-sni-topology.svg)

## 环境要求

- Unraid **7.4.1 或更高版本**
- Linux **amd64**
- 从源码构建需要 Go **1.27**
- 远程访问需要 TLS 证书和私钥

## 安装

首个版本发布后，打开 Unraid 的 **Plugins → Install Plugin**，输入以下发布清单地址。插件管理器会下载并校验清单指定的软件包。

```text
https://github.com/lrvy/unraid-cli/releases/latest/download/unraid-cli.plg
```

本地开发时可以从源码构建。

```sh
git clone https://github.com/lrvy/unraid-cli.git
cd unraid-cli
make build
```

输出：

- `dist/unraid-agent`：NAS 服务和本地 Token 管理
- `dist/unraid-cli`：远程客户端

## 快速开始

在隔离的 Unraid 测试主机上新开一个 Bash，在仓库目录中依次运行下面的命令。使用 `make build` 生成的 Linux/amd64 程序，也可以把 `UNRAID_BIN_DIR` 设为同时包含两个程序的目录。示例新建私有状态目录，用一天有效的 TLS 证书在回环地址启动独立 Agent。如果 19449 端口已被占用，请先设置 `QUICKSTART_PORT`。

```bash
set -eu
umask 077
bin=${UNRAID_BIN_DIR:-"$PWD/dist"}
lab=$(mktemp -d)
port=${QUICKSTART_PORT:-19449}
agent="https://127.0.0.1:$port"
pid=
cleanup() {
  if [ -n "$pid" ]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi
  rm -rf -- "$lab"
}
trap cleanup EXIT
admin() { "$bin/unraid-agent" --state-dir "$lab/state" "$@"; }
client() {
  local token=$1
  shift
  SSL_CERT_FILE="$lab/cert.pem" "$bin/unraid-cli" --server "$agent" --token-file "$token" --json "$@"
}
reader=$(admin token issue --actions system.time.get --targets host --out "$lab/reader.token")
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -config /dev/null -subj /CN=quickstart \
  -addext 'subjectAltName=IP:127.0.0.1' -keyout "$lab/key.pem" -out "$lab/cert.pem" 2>"$lab/openssl.log"
"$bin/unraid-agent" --state-dir "$lab/state" --adapters native --listen "127.0.0.1:$port" \
  --tls-cert "$lab/cert.pem" --tls-key "$lab/key.pem" >"$lab/agent.log" 2>&1 &
pid=$!
for i in {1..50}; do
  if client "$lab/reader.token" info >/dev/null 2>&1; then break; fi
  kill -0 "$pid"
  sleep 0.2
done
```

读取令牌可以查看授权的工作流并查询主机时间。这个首次查询只需上一步签发的令牌，可直接在原版系统运行。

```bash
client "$lab/reader.token" info
client "$lab/reader.token" workflows
client "$lab/reader.token" call system.time.get
```

写入示例会停止一个容器。请选择可以停止的一次性测试容器，默认名称为 `cli-test`，可通过 `QUICKSTART_CONTAINER` 更换。操作令牌只能检查和停止这个完整容器 ID。两条命令都输出 JSON，停止命令还会把标准错误中的请求 UUID 保存到文件。

```bash
container=${QUICKSTART_CONTAINER:-cli-test}
id=$(docker inspect --type container --format '{{if .State.Running}}{{.Id}}{{end}}' "$container")
[[ $id =~ ^[0-9a-f]{64}$ ]]
admin policy set --only-write-domain docker >/dev/null
operator=$(admin token issue --actions docker.inspect.get,docker.lifecycle.stop \
  --targets "$id" --out "$lab/operator.token")
op() { client "$lab/operator.token" "$@"; }
input=$(printf '{"target":"%s"}' "$id")
op call docker.inspect.get --input "$input"
op call docker.lifecycle.stop --input "$input" --apply 2>"$lab/request.id"
```

用请求 UUID 回查回执，再带上同一 UUID 和相同输入重试停止操作。两条命令都返回原来的运行 ID。

```bash
request=$(cat "$lab/request.id")
op run lookup "$request"
op call docker.lifecycle.stop --input "$input" --apply --request-id "$request" 2>"$lab/replay.id"
```

撤销两个令牌，并恢复只读策略。

```bash
admin token revoke "$operator"
admin token revoke "$reader"
admin policy set --global read_only >/dev/null
```

退出示例 Bash 后，独立 Agent 会停止，临时状态、密钥和令牌会被删除。所选容器保持停止状态。

```bash
exit
```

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

## 高级工作流与本地策略

下列示例从 `AGENT_URL` 读取 Agent 地址，从 `TOKEN_FILE` 指定的私有文件读取令牌。请使用具有对应动作和目标授权的令牌，执行写入时还需开启该域的写权限。

```sh
ctl() { dist/unraid-cli --server "$AGENT_URL" --token-file "$TOKEN_FILE" --json "$@"; }
```

- **重试写请求。** 留存标准错误输出的请求 UUID，通过 `ctl run lookup "$REQUEST_ID"` 查询回执。如需重发，在原动作和原输入后加上 `--apply --request-id "$REQUEST_ID"`。
- **在容器内执行一次命令。** Agent 私有文件 `STATE_DIR/state.json` 中的 `exec_allowlist` 保存获准的主机参数数组，`container_exec_allowlist` 以完整容器 ID 为键，分别保存每个容器获准的参数数组。容器需处于运行状态并提供 `/usr/bin/timeout`。例如，批准 `["/usr/bin/id","-u"]` 后，在 `container-exec.json` 中将 `target` 设为完整容器 ID，将 `argv` 设为该数组，然后运行 `ctl call docker.container.exec --input-file container-exec.json --apply`。
- **更新连接了两个网桥的 DockerMan 容器镜像。** 在 `image-update.json` 中将 `target` 设为完整容器 ID，将 `networks` 设为容器连接的全部自定义本地网桥，例如 `["backend","frontend"]`。令牌需有 `docker.container.update_image` 的执行权限，并获准访问该容器 ID、`network:backend` 和 `network:frontend`。先用 `ctl plan docker.container.update_image --input-file image-update.json` 查看计划，再用返回的计划 ID 执行 `ctl call docker.container.update_image --input-file image-update.json --plan "$PLAN_ID" --apply`。容器仅使用内建 bridge 或 none 时可省略 `networks`。
- **观察存储池维护。** 对已获授权的池，运行 `ctl call storage.pool.maintenance.status --input '{"pool":"cache","operation":"scrub"}'` 查询状态。用同一输入调用 `storage.pool.maintenance.start --apply` 可启动任务，再用请求 UUID 查询进度和结果。池名及操作需与已挂载的文件系统相符。
- **领取官方 API 密钥。** `identity.apikeys.create` 成功后，结果证据会包含限时领取引用。使用原令牌及创建时的名称运行 `ctl credential claim "$CLAIM_REF" --target "apikey_name:$KEY_NAME" --out official.key`。CLI 将密钥写入新建的私有文件，终端只显示保存状态。
- **确认通知送达。** 可在 Agent 私有状态中将 `notification_receipt_url` 设为接收方的回执服务地址。调用 `system.notifications.send` 后，用请求 UUID 查询。送达状态会保持待确认，直到接收方返回与该事件相符的确认或拒绝结果。

### 更新到本机具备升级资格的 Unraid 版本

使用上面的 `ctl`。令牌需要具备 `host` 目标下的相应 OS 操作权限，本地策略也需允许软件域写入。

1. 运行 `ctl call software.os_update.refresh --apply`，再运行 `ctl call software.os_update.check`。确认当前分支的 `values.report_status` 为 `update_available`、`values.report_eligible` 为字符串 `"true"`，记录所选版本 `report_version` 和 ZIP 摘要 `report_sha256`。
2. 将 `{"sha256":"<report_sha256>"}` 写入 `release.json`，其中占位符替换为刚读到的完整摘要。运行 `ctl plan software.os_update.prepare --input-file release.json`，再以返回的计划 ID 运行 `ctl call software.os_update.prepare --input-file release.json --plan PLAN_ID --apply`。Agent 使用本机具备升级资格的注册信息访问固定的官方发行查询端点，再从官方下载主机获取该版本的 PLG。
3. 确认 prepare 回执为 `succeeded`。将 `results[0].evidence.values` 中的 `version` 和 `release_sha256` 与所选报告核对，并记录缓存 PLG 的摘要 `plugin_sha256`。将 prepare 回执的 `request_id` 写入 `apply.json`，格式为 `{"prepared_request":"<prepare 请求 UUID>"}`。在阵列已停止的维护窗口，使用同一令牌运行 `ctl plan software.os_update.apply --input-file apply.json`，再运行 `ctl call software.os_update.apply --input-file apply.json --plan APPLY_PLAN_ID --apply`。保存此次 apply 的请求 ID。
4. 重启进入已暂存的版本后，运行 `ctl run lookup APPLY_REQUEST_ID`。Agent 读到新的启动 ID 和预期的运行版本后，原 apply 回执才可变为 `succeeded`。

如果在 Unraid Account 中选定了其他受支持版本，可在 `release.json` 中同时填写该版本的 `version` 和官方 ZIP 的 `sha256`。官方发行服务须批准本机获取这个确切版本。重启前可使用 `software.os_update.cancel` 撤销已暂存的变更。

已安装的 7.4.1 开发客机验证了读取缓存报告、断网刷新失败，以及拒绝准备当前版本。访问真实发行服务并启动更高版本，仍待具备本机许可和适用升级版本时验收。[软件实测记录和 CLI 示例](docs/SOFTWARE-COVERAGE.md#stable-release-and-reboot-requirements)

## 文档

| 文档 | 内容 |
| --- | --- |
| [`docs/SPEC.md`](docs/SPEC.md) | 产品契约与验收标准 |
| [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) | 分层、后端与设计边界 |
| [`docs/COVERAGE.md`](docs/COVERAGE.md) | 逐动作测试状态与证据 |
| [`docs/IDENTITY-ACCESS.md`](docs/IDENTITY-ACCESS.md) | 身份操作及其官方 API 权限 |
| [`docs/FLASH-BACKUP.md`](docs/FLASH-BACKUP.md) | 创建、校验和下载启动盘备份 |
| [`docs/RELATED.md`](docs/RELATED.md) | 先前方案评审与设计边界 |

## 开发

```sh
make test          # go vet + go test -race
make build         # 构建两个程序
make openapi       # 生成 OpenAPI 文档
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

测试使用合成后端，不写入宿主机。

## 贡献

开发环境、测试命令和 PR 清单见 [`CONTRIBUTING.md`](CONTRIBUTING.md)。安全问题按 [`SECURITY.md`](SECURITY.md) 处理。

## 许可

MIT，见 [`LICENSE`](LICENSE)。

## 版本兼容矩阵

| `unraid-cli` | Unraid OS | WebGUI（`unraid/webgui`） | Unraid API | Agent OpenAPI |
| --- | --- | --- | --- | --- |
| `v0.1.0` | 7.4.1 | 7.4.1 | 4.37.12（`4.37.12+023a3ca0`） | 3.0.3（按令牌、策略及可用后端筛选路径） |

`v0.1.0` 探测：Unraid 7.4.1、WebGUI 7.4.1、`dynamix.unraid.net` 4.37.12
（`4.37.12+023a3ca0`）、内核 6.18.64-Unraid、PHP 8.4.28。GraphQL 校验：
`AgentVersion`、`AgentSystemInfo`。

来源：[Unraid 7.4.1 发布说明](https://docs.unraid.net/unraid-os/release-notes/7.4.1/)、
[`unraid/webgui` 7.4.1](https://github.com/unraid/webgui/releases/tag/7.4.1)。
