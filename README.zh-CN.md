# unraid-cli

[English](README.md) · [项目契约](docs/SPEC.md) · [动作覆盖表](docs/COVERAGE.md)

[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License: MITNC-1.0](https://img.shields.io/badge/License-MITNC--1.0-red.svg)](https://github.com/the-shop/mitnc/blob/main/LICENSE)

面向 **Unraid 7.4.1+** 的受限 Token 远程管理：**计划 → 应用 → 回执**。

Go CLI 加一个 NAS 本机服务。每个动作都按权限限制（令牌写明**能做哪些动作、对哪些目标做**），写操作可先 `--dry-run` 预演，每次派发只执行一次并留下可事后查询的持久回执，不依赖 WebUI。

> **环境要求**
>
> - **Unraid 7.4.1 或更高**，**amd64**
> - 监听地址超出回环时需要 TLS 证书和私钥
> - 仅从源码构建时需要 Go **1.27**

安装 · 快速开始 · 安全 · 集成 · 文档 · 故障排查

## 安装

在 Unraid 的 **Plugins → Install Plugin** 页面输入发布清单地址即可安装：

```text
https://github.com/lrvy/unraid-cli/releases/latest/download/unraid-cli.plg
```

插件管理器会下载并校验清单指定的包。Community Applications 上架审核中。

本地从源码构建：

```sh
git clone https://github.com/lrvy/unraid-cli.git
cd unraid-cli
make build
```

输出 `dist/unraid-agent`（NAS 服务 + 本地 Token 管理）和 `dist/unraid-cli`（远程客户端）。

## 快速开始

### 1. 查看服务

默认监听 `127.0.0.1:19443`。把 `tower.local` 换成你的服务器地址。

```bash
curl --fail --silent --show-error http://tower.local:19443/info
```

### 2. 签发 Token

在 Unraid WebUI 的 **Settings → Network Services → UnraidCLI → Access tokens** 里选模板或权限组，点 **Issue token**。密钥只显示一次；复制到私有文件并 `chmod 600`。用 **Edit** 可以在保留密钥的情况下替换权限，也可以在此轮换密钥或吊销令牌。

- **Read**：只读一个域（如 `docker:read`）或所有域（`*:read`）。
- **Write**：包含同一域的 Read。`system:write` 包含发送通知。**Exec** 必须单独授权，包括拉取镜像、存储维护等任务。写入和 Exec 仍受全局及域策略限制。
- **模板**：`read-only`（只读）、`docker`、`storage`（存储和共享）、`automation`（所有域读写，不含 Exec）和 `admin`（含 Exec）。

权限组覆盖**所有目标**，也包括日后新增到该组的动作。若要限制目标，勾选 **Restrict targets**，输入用逗号分隔的资源键；保存时会将这份目标列表应用到当前选中的每个动作。留空代表所有目标。

也可以在 NAS 命令行本地签发，每个令牌选择一种授权方式：

```sh
unraid-agent token issue --template read-only --out reader.token
unraid-agent token issue --group docker:write --group system:read --out operator.token
unraid-agent token issue --grant system.time.get:host --out clock.token
unraid-agent token issue --actions system.time.get --targets host --out legacy.token
```

`--group` 可重复，也可以用逗号分隔。要为不同动作分配各自的目标，可重复使用 `--grant action:target,target`。权限组或模板、`--grant`、旧版 `--actions` / `--targets` 三种方式不能混用。

### 3. 读一个东西

```bash
export URAID="https://tower.local:19443"      # 或 http://127.0.0.1:19443
export TOKEN=./reader.token

unraid-cli --server "$URAID" --token-file "$TOKEN" actions --domain system
unraid-cli --server "$URAID" --token-file "$TOKEN" call system.time.get
```

`actions` 列出这个 token 能看到什么（`--domain`、`--effect read|write|exec`、`--search`、`--write`）。
`--output json|jsonl|table` 选择输出格式。

### 4. 做一次写操作（先计划，再应用）

使用有 Docker 写入权限的令牌，并在本地策略中允许写入。

```bash
export TOKEN=./operator.token
# 1) 预演：只出计划不执行
unraid-cli --server "$URAID" --token-file "$TOKEN" --dry-run \
  call docker.lifecycle.stop --input '{"target":"<完整容器ID>"}'

# 2) 带计划 ID 应用；stderr 会打印请求 UUID
unraid-cli --server "$URAID" --token-file "$TOKEN" \
  call docker.lifecycle.stop --input '{"target":"<完整容器ID>"}' --apply

# 3) 之后查回执（重启后仍可查）
unraid-cli --server "$URAID" --token-file "$TOKEN" run lookup "$REQUEST_ID"
```

退出码：`0` 成功，`2` 用法/授权/输入被拒，`3` 后端或 agent 错误。诊断信息走 stderr，所以 `stdout | jq` 始终安全。

## 安全与隐私

> [!WARNING]
> 不要把 agent 端口直接暴露到公网；远程（非回环）监听必须用 TLS。

- **受限 Token**：令牌带「可调用的动作 + 每个动作可触及的 target」（如 `docker.lifecycle.stop` 只对某个容器 ID、`shares.config.get` 只对 `share:media`）。它不能自我扩权；只有插件设置页（本地管理员）能改或签发。
- **网络上没有管理接口**：签发、编辑、轮换、吊销都在插件本地设置页，agent 的 HTTP/MCP 面不能签发 token。
- **读写策略**：全局与按域的 `read_only` / `read_write` 叠加在令牌之上；读从不要求 `read_write`。
- **预检**：每个写操作都有计划（`--dry-run`）；派发按请求 UUID 幂等并留下回执。
- **敏感路径**：令牌密钥只以 SHA-256 摘要形式存在私有状态目录（`STATE_DIR`，默认 `/mnt/user/appdata/unraid-cli/state`）。
- **TLS**：设置 `TLS_CERT` 和 `TLS_KEY`；非回环监听在无 TLS 时拒绝启动。

## 集成

| 客户端 | 方式 |
| --- | --- |
| `unraid-cli`（CLI） | `--server URL --token-file FILE` —— `actions`、`call`、`plan`、`run lookup` |
| MCP 客户端（Claude、Cursor…） | Streamable HTTP `POST /mcp`（JSON-RPC 2.0，协议 `2025-11-25`，`Authorization: Bearer <token>`）；工具由 catalog 生成（`unraid_<action_id>`）并按令牌授权过滤 |
| 普通 HTTP / 脚本 | REST + 生成的 OpenAPI 3.0.3（`/openapi.json`） |

MCP 端点每次请求都重新认证 bearer，维护 `Mcp-Session-Id` 会话；tool 调用与 REST 走同一条 workflow（计划 → 派发 → 回执）。

## 配置

插件设置存在 `/boot/config/plugins/unraid-cli/unraid-cli.cfg`：

| 设置 | 默认 | 用途 |
| --- | --- | --- |
| `SERVICE` | `enable` | 设为 `disable` 后开机不启动服务。 |
| `STATE_DIR` | `/mnt/user/appdata/unraid-cli/state` | 私有状态目录。 |
| `LISTEN` | `127.0.0.1:19443` | 监听地址；非回环需 TLS。 |
| `TLS_CERT` | 空 | PEM 证书路径。 |
| `TLS_KEY` | 空 | PEM 私钥路径。 |

重启：`/etc/rc.d/rc.unraid-cli restart`。日志：`/var/log/unraid-cli.log`。
WebUI 页面：**Settings → Network Services → UnraidCLI**（endpoint、访问策略、tokens）。

## 故障排查

- **服务** —— `curl http://127.0.0.1:19443/info` 应返回 agent 信息；日志在 `/var/log/unraid-cli.log`。
- **403 / 调用被拒** —— 令牌缺少该动作或目标、域是 `read_only`，或者写操作没带 `--apply`。
- **`unknown action`** —— `unraid-cli actions` 查看这个令牌能看见哪些动作。
- **Docker 容器动作要完整 64 位 hex 容器 ID** —— 可用 `docker.container.list`（host 读）或 Docker 页面查。
- **报告问题** —— 在 <https://github.com/lrvy/unraid-cli/issues> 提 issue，附动作、回执请求 UUID 和相关日志。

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

MITNC-1.0（MIT + NO CLAUDE），见 [`LICENSE`](LICENSE)。

## 版本兼容矩阵

| `unraid-cli` | Unraid OS | WebGUI（`unraid/webgui`） | Unraid API | Agent OpenAPI |
| --- | --- | --- | --- | --- |
| `v0.1.0` | 7.4.1 | 7.4.1 | 4.37.12（`4.37.12+023a3ca0`） | 3.0.3（按令牌、策略及可用后端筛选路径） |

`v0.1.0` 探测：Unraid 7.4.1、WebGUI 7.4.1、`dynamix.unraid.net` 4.37.12
（`4.37.12+023a3ca0`）、内核 6.18.64-Unraid、PHP 8.4.28。GraphQL 校验：
`AgentVersion`、`AgentSystemInfo`。

来源：[Unraid 7.4.1 发布说明](https://docs.unraid.net/unraid-os/release-notes/7.4.1/)、
[`unraid/webgui` 7.4.1](https://github.com/unraid/webgui/releases/tag/7.4.1)。
