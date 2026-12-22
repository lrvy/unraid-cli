# unraid-cli 代码 Review 结论（2026-12-22）

评审基于 `88ea6f0`，评审后的修复提交以仓库历史为准。


Base: `/workspace/personal/unraid-cli` @ `88ea6f0`（chore(license): switch to MITNC-1.0）
规模：132,531 行 Go / 716 文件 / 14 个 internal 包（adapters 83k、server 17.6k、catalog 5.1k、cmd/unraid-agent 2k）。

## 1. 结论（verdict）

代码的**安全基线高**（grant fail-closed、`os.Root`、私有权限校验、plan 绑定 input hash、strict JSON、
fail-closed 输出校验），`go build`/`go vet` 全绿，catalog 307 个 action 无重复。
**最大风险是「写后失败的回滚不完整」这一族问题**：多处「先写盘/先建对象 → 再校验/再 reload →
失败直接 return」没有回滚，会留下半应用状态或永久阻塞（Docker 部署、VM 定义、网络配置、
CommunityInstall 模板、存储计划）。其次是 artifacts 临时文件清理顺序（已有测试失败），
以及 capabilities 探测协程无 recover 会让能力观测永久降级。

**测试红是环境问题**（不是产品缺陷，也不是 flaky）：容器里 `TMPDIR=/opt/data/cache/scratch`
（FUSE shfs）不支持 `renameat2(RENAME_NOREPLACE)` → EINVAL → 56 个测试红；
`TMPDIR=/tmp` 下同一测试 `ok 0.026s`。两次全量跑都是 56（确定性）。
代码侧仍无 EINVAL fallback（`native_share_files_rename.go:11`），属健壮性缺口。

## 2. P0（无真正 P0）

没有发现可直接造成数据破坏或权限绕过的 P0。唯一「P0 观感」的 56 个红测试确认是环境所致。

**验证**：`TMPDIR=/tmp go test ./internal/...` → 12 个包全 `ok`（adapters 20.9s、server 29.8s）。
`TMPDIR=/opt/data/cache/scratch` 下 56 FAIL。**同一个 HEAD、同一份代码**，只有 TMPDIR 不同。

**已修但未提交**（review 期间发现工作区被改，属于 P1 #1/#2，已由队友完成）：
- `internal/artifacts/flash.go` — defer 顺序已调正（先 register Remove 再 register Close）
- `internal/capabilities/registry.go` — 探测 goroutine 已加 recover + defer 收尾（`registry_test.go` 加了测试）
- 验证：`go test ./internal/capabilities` ok；`TMPDIR=/tmp go test ./internal/artifacts` ok

## 3. P1（建议在下一个 release 前修）

| # | 领域 | path:line | 问题 | 修法 |
|---|---|---|---|---|
| 1 | artifacts | `internal/artifacts/flash.go:262-263` | `defer f.Close()` 注册在 `defer os.Remove(f.Name())` 之前 → LIFO 先 unlink 再 close；失败路径在 FUSE 留 `.fuse_hidden*`；这就是 `TestFlashStorePublishesOnlyValidatedArchives` (flash_test.go:88) 的失败原因 | 调 defer 顺序（先注册 Remove 后注册 Close）或失败路径先 Close 再 Remove |
| 2 | capabilities | `internal/capabilities/registry.go:64-77` | 探测 goroutine 无 recover：panic 直接杀进程；`probe` 忽略 ctx 卡死 → `r.pending` 永不置 nil，之后 Snapshot 每次等 3s 返回空 → 发现接口隐藏全部 action 直到重启 | 加 `defer recover()` + defer 保证 pending=nil/close(done)/解锁；加 watchdog |
| 3 | Docker deploy 回滚 | `internal/adapters/docker_deploy.go:612` | `create` 成功验证后 `start` 失败直接返回，遗留同名 created 容器；重试命中 `ErrContainerExists` 永久阻塞 | 失败时 stop/remove 补偿；区分新建失败/启动失败 |
| 4 | VM 磁盘原子性 | `internal/adapters/native_vm_disks.go:225` | 3 处失败 return 未 `os.Remove(p.local)`、未撤销 attach；新建目录不回收 | 每条失败路径逆序 cleanup |
| 5 | VM define 不回滚 | `internal/adapters/native_vm_management.go:394-404` | define 写新 XML 后校验失败直接 `errTarget`，旧定义 `old` 未恢复 | 失败时用 old 重新 define |
| 6 | 网络半应用 | `internal/adapters/native_network_extra.go:547` | 写 cfg + reload 6 个服务，任一失败/超时不回滚 | `WithoutCancel` 写回 before 并重 reload |
| 7 | WG 读回失败 | `internal/adapters/native_network_*.go` | `wgState` 读失败直接 return，恢复分支不执行 | 读失败走恢复分支 |
| 8 | proxy 写后失败 | `internal/adapters/native_network_proxy.go:362-373` | disk.Write 后 apply 失败/读回不等 → 不回滚 | 回滚 before 重 apply |
| 9 | CommunityInstall | `internal/adapters/native_software_apps.go:230` | 发模板后 caDeploy 失败不回滚；`caInputs:154` 有模板即 errTarget → 永久无法重装 | 失败删同 inode 模板+清容器 |
| 10 | 凭据权限 | `internal/adapters/native_system_credentials.go:139` | 明文凭据用 `disk.Write` 无 `requirePrivate`；FAT /boot 下可被非 root 读 | 用私有权限校验写入 |
| 11 | 许可证私钥权限 | `internal/adapters/native_identity_registration.go:181` | 落盘后未校验 mode/owner | 统一私有权限封装，fail closed |
| 12 | storage 转换 | `internal/adapters/native_pool_convert.go:16-25` | 允许 raid 级别转换但无 confirm 检查 | 强制 confirm 前置 |
| 13 | storage schedule | `internal/adapters/native_storage_schedule.go:185` | 写 saved 后 tool 失败不回滚 | 回写 before |

## 4. P2（节选，完整见两份子报告）

**server/catalog（REPORT-server.md，15 条）**
- `internal/server/files.go:207-230` `/credentials` 无配额、单 secret 可 ~1MiB、每条一个 timer。
- `internal/server/identity_graph.go:75-89` issued API key 明文无 TTL sweep。
- `internal/server/admission.go:20-35` 跨进程资源租约只覆盖 container/plugin/task，share/vm/disk/network 无。
- `internal/server/files.go:125-135` artifact 读取用 `os.Open`（跟符号链接）无 `O_NOFOLLOW`。
- `internal/server/server.go:372-392` GET /runs/{id} 观察占用全局 dispatch slot（可被反复 GET 阻塞写）。
- `internal/server/docker_collection.go:86-88,103-105` `rows[0]` 未检查 len → index panic。
- `internal/catalog/software_ignored.go:17..57` versions 数组无 MaxItems。
- `internal/server/domains.go:791-814` 先 Save 再 validatedOutput → 坏回执落盘后 GET 永久 500。
- `internal/server/workflow.go:198,256-258` 把 `e.Error()` 拼进 502 响应（信息泄露）。
- `internal/catalog/openapi.go:67` 路径参数名 `/runs/by-request/{requestId}` vs 实际 `{request}`。
- `internal/config/config.go:219-232` `state.json` 读取未校验 regular/owner/0600。
- `internal/server/files.go:76-79` 上传文件名未拒绝控制字符/非法 UTF-8。

**adapters（REPORT-adapters.md）**
- 写路径缺少统一的 `applyWithRollback` helper（本次最大的模式级问题）。
- `native_software.go:312-314,574` 版本比较语义需复核 + 补测试。
- `native_software_os_cancel_journal.go:141-143` journal 校验语义需补测试。

## 5. 验证过的正面事实（别「优化」掉）

- `catalog.Actions` 307 个 action / 0 重复 ID / 164 workflow（本地跑程序实算）。
- `internal/adapters/authorization.go`：`g.action == action && slices.Equal(g.keys, keys)` 精确匹配，fail closed。
- `go build ./...`、`go vet ./...` 绿。
- 认证/授权/plan 绑定/回执校验闭环完整（REPORT-server.md §3 详列）。

## 6. 环境事实（复现用）

```
$ go test ./internal/...        # TMPDIR=/opt/data/cache/scratch (FUSE shfs)
56 FAIL（两次都是 56，确定性）
$ TMPDIR=/tmp go test ./internal/adapters -run 'TestNativeShareDirectoryCreate|TestNativeInactivePlugin'
ok  0.026s
renameat2(RENAME_NOREPLACE): /opt/data/cache/scratch → EINVAL; /tmp → 0; /dev/shm → 0
root cause: internal/adapters/native_share_files_rename.go:11 裸 syscall，无 EINVAL fallback
```

## 7. 优化计划（按此顺序，一 PR 一项）

**P1a（小，先做）**
1. `internal/artifacts/flash.go` defer 顺序 → 让 `TestFlashStorePublishesOnlyValidatedArchives` 转绿。
2. `internal/capabilities/registry.go` 加 recover + defer 收尾（防能力观测永久降级）。
3. `internal/catalog/openapi.go:67` 参数名对齐（一行）。
4. `internal/server/docker_collection.go` len 检查（几行）。

**P1b（中）**
5. `native_share_files_rename.go` 加 EINVAL fallback（可选，见 owner 决定）。
6. 写后回滚统一 helper（`applyWithRollback`）+ 逐个接入：docker_deploy、vm_disks、vm_management、
   network_extra、network_proxy、software_apps、storage_schedule。
7. 私有权限写入统一封装（credentials / identity_registration）。
8. `pool_convert` 加 confirm 前置。

**P2（后面）**
9. server 侧：credentials 配额、issued key sweep、资源租约扩到全部 target、artifact `O_NOFOLLOW`、
   观察不占 dispatch slot、Save 前 validatedOutput、错误信息脱敏、config 校验。

## 8. 需要 owner 拍板

1. 是否给 `renameShareFile` 加 EINVAL fallback（影响容器/CI 测试能否绿；不影响生产 fs）。
2. 「写后失败回滚」是否统一成 helper 一并重构（工作量 M，收益高）。
3. 私有权限写入（0600）在 FAT /boot 上不生效时，fail closed 还是降级告警。

## 9. 子报告

- `/opt/data/cache/scratch/review/REPORT-server.md`（15.7 KB）
- `/opt/data/cache/scratch/review/REPORT-adapters.md`（6.4 KB）
- 原始材料 `/opt/data/cache/delegation/live/deleg_c677286a/task-{0,1}.log`
