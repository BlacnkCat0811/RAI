# RAI 工程约定

个人自用 iOS 跑步应用：原生 SwiftUI（iOS 18+，Swift 6）+ Go 模块化单体（Go 1.27，PostgreSQL 18，pgx/v5，sqlc，API 与 Worker 同镜像）。
详细架构见 `docs/ARCHITECTURE.md`，本机与真机操作见 `README.md` 与 `ios/RAI/README.md`。

## 工作区地图

- `apps/server/`：服务端代码（`cmd/rai`、`cmd/rai-backtest`、`cmd/rai-fit-export`、`internal/`、`migrations/`、`queries/`、`integration/`）
- `ios/RAI/`：iOS 客户端（`App/` 为 App target，`Sources/SyncCore`、`Sources/ProductCore`、`Sources/RAICompression` 为 SwiftPM 包，`AppTests/`、`UITests/`）
- `contracts/`：OpenAPI 契约（`openapi-v2.yaml`）、`CHANGELOG.md`、协议说明（现行 Workout 同步协议为 `sync-v6.md`）与共享 fixtures
- `deploy/`：发布模板与数据库角色权限（`deploy/postgres/roles.sql`）
- `scripts/local/`：本机工具链、测试与真机验收脚本
- **只读区域（禁止修改）**：根目录 `RAI-*.md` 原始方案原文、`docs/archive/`、`scripts/archive/`

## 不可逾越的红线

### 1. 数据安全、隐私与生产库边界
- 自动化测试与开发验证仅使用合成数据，严禁向生产数据库写入或修改数据；严禁自动部署、切换线上入口或迁移真实数据。
- **允许对云服务器生产数据库执行只读排查**（如检查任务、摄取、发布状态、错误码、计数、执行计划或只读导出），查询必须严格只读（纯 `SELECT` / 只读事务），不得产生任何写副作用。
- 严禁提交凭证、个人 IP 或含个人健康衍生特征的本地导出文件（仅放 `.local/`）；日志、错误响应、代码注释与文档严禁包含健康数值、GPS、心率序列、设备令牌、DSN 或底层 SQL 错误。排查生产库时默认只输出状态、计数、错误码与结构摘要，不导出或留存敏感原始载荷。

### 2. 产品与客户端边界（由 `scripts/check-product-boundaries.py` 强制）
- 仅做原生 iOS 客户端，不增加 Web、独立 Watch 或桌面客户端。
- HealthKit 严格只读（`requestAuthorization(toShare: [])`，禁止写入或删除健康数据）。
- `WorkoutKit` 与 `WorkoutScheduler`（训练课表日程，需用户单独授权）只允许出现在 `ios/RAI/App/Watch/`（门禁按子串检查，注释也算）；该目录负责能力测试预览、训练课表对账与读 `HKWorkout.workoutPlan`。禁止 `UserNotifications`（推送通知）以及访问模型 `candidate` 通道。
- App 不自行复刻服务端模型算法；数据不足时留空并如实说明原因，不补 0。

### 3. 同步、事务与分析不变量
- **原始载荷优先**：客户端原始 JSON 字节原样落库，服务端只投影已知字段，未知字段/样本留在原文中不阻断整包；上传不可变，重试返回原回执。
- **原子提交与水位**：原始事实、删除屏障/墓碑、提交日志、分析待办与最终回执必须在同一事务提交；由 `datasets` 行锁产生 `commit_rev` 提交顺序，禁止用数据库 sequence 当下载水位。
- **删除语义**：Workout（protocol-6）与外部 VO₂ 不做删除同步，服务端不根据快照缺席推断删除；仅日常健康 `daily-facts`（HRV、静息心率、睡眠）上传 HealthKit `deletedObjects` 写墓碑，且恢复模型不得因窗口内有墓碑就整体阻断出分。既有显式删除屏障保持优先，旧上传不得复活已删 UUID。
- **解耦与最小权限**：同步不得依赖备份、恢复、迁移、全库摘要或全量重算；API 与 Worker 使用最小权限角色（`rai_api` / `rai_worker`），API 不自动迁移、不自动建数据集、不直接修改模型通道。
- **诚实结果**：尚未实现的接口或算法不得伪装成功，Worker 不得假装完成分析。

## 代码与模块边界（由 `scripts/check-boundaries.py` 强制）

- **在线图隔离**：`httpapi`、`syncing`、`jobs`、`storage/postgres` 禁止导入 `internal/admin`、`migrations`、`goose`、`internal/runfitness/backtest`、`internal/fitimport`。
- **最小权限 SQL 边界**：`storage/postgres` 生产代码禁止直接访问 `model_input_receipts`（必须留在 `SECURITY DEFINER` 函数内），且 `rai_commit_typed_model_input` 只能通过 `writeTypedModelInput` 统一调用以保留错误码映射。
- **领域包纯函数化**：`analysis`、`training`、`workoutfeatures`、`workoutdomain`、`trainingload`、`runfitness`、`trainingeffect`、`lactatethreshold`、`vo2maxexternal`、`recovery`、`readiness`、`sessionrecovery`、`athletemodel`、`runfitness/backtest`、`fitimport` 保持纯计算，禁止 I/O（数据库/网络/文件）、`time.Now(`、`rand.` 及脚本禁止的跨模型依赖。
- **退役清理**：生产代码禁止导入已退役的 `performance`/`runningability` 包或使用 `v60` 标识符。

## 高风险改动联动清单

- **修改数据库结构 / SQL**
  1. 已提交的 `apps/server/migrations/*.sql` 不可改动，只能新增编号迁移。
  2. 同步更新 `apps/server/migrations/checksums.json` 与 `postgres.RequiredSchemaVersion`。
  3. 若新增/变更表、列或 `SECURITY DEFINER` 函数，同步更新 `deploy/postgres/roles.sql`（由 `TestRolesSQLMatchesMigrations` 强制校验与迁移 `GRANT` 一致）。
  4. 修改 schema 或 `queries/` 后重新运行 `sqlc generate`，保持 `internal/storage/postgres/dbgen` 与 `sqlc diff` 一致。
  5. 新增或修改在线 API 读写路径、存储 SQL 或 Worker 任务时，集成测试须通过 `runtimeRoles(t, f)` 使用最小权限角色（`rai_api` / `rai_worker`）执行被测路径；`f.s`（数据库 owner）仅用于造前置数据与断言落库结果。
- **修改模型算法、参数或产物契约**
  1. 任何改变 `modelmanifest.Current()` 的改动，必须在 `apps/server/internal/modelrelease/releases.json` 追加新栈并删掉最旧项——**始终只保留 2 项（当前构建栈 + 线上回滚栈）**，严禁覆写已上线条目。
  2. 未完全接入参数哈希的模块（VO₂ 次极量及四个诊断模块）改公式时必须同步改设计字符串或版本号。
- **修改 HTTP 接口或同步合同**
  1. 同步更新 `contracts/openapi-v2.yaml`、`contracts/CHANGELOG.md`、`docs/API.md`、`apps/server/cmd/rai/main.go` 中 `rai version` 的 `openapi` 版本号，以及受影响的共享 fixtures（服务端与 iOS）。
  2. 运行 `scripts/local/contracts.sh` 校验 OpenAPI。
- **修改 iOS 代码**
  1. 本机无 `xcodegen`，`ios/RAI/RAI.xcodeproj/project.pbxproj` 手工维护：在 `App/`、`AppTests/`、`UITests/` 增删 `.swift` 文件时必须同步更新 `project.pbxproj`（`PBXBuildFile`、`PBXFileReference`、对应 Group、对应 target 的 Sources 阶段）；`Sources/` 与 `Tests/` 属 SwiftPM，无需改工程。
  2. 改 UI 时保持并同步 `accessibilityIdentifier`，避免依赖中文文案断言。

## 本机验证与测试阶梯

所有开发、回归、性能测试与真机验收后端均在**本机 Mac** 执行（无远端测试库回退；云服务器仅用于线上运行与按需只读排查）。工具链（Go 1.27.3、PG 18.6、sqlc 1.31.1、Node 22.23.2）安装在 `.local/`，统一通过 `scripts/local/` 脚本运行以隔离环境和屏蔽外部 `RAI_DATABASE_URL`。

| 改动范围 | 必跑 / 推荐命令 |
| --- | --- |
| 日常快速反馈（Go） | `scripts/local/test.sh quick` 或 `scripts/local/test.sh unit -run ... ./pkg` |
| Go 完成门禁（必跑，不可用 `quick` 替代） | `scripts/local/test.sh gate`（`gofmt` + `-race` 单测 + `go vet` + 依赖/产品边界 + 隔离 PG18 迁移/权限一致性与 `rai_api`/`rai_worker` 运行时角色冒烟测试） |
| SQL / 事务 / 存储改动 | 在 `gate` 基础上加跑受影响的 `scripts/local/test.sh integration -run ... ./integration` |
| 全量后端回归 | `scripts/local/test.sh full`（uncached `-race`、`sqlc diff`、全量隔离 PG18 回归） |
| OpenAPI 合同改动 | `scripts/local/contracts.sh` |
| iOS SwiftPM（`Sources/`） | `scripts/local/test.sh swift`（可用 `--filter`） |
| iOS `App/` 改动（`swift` 不覆盖 `App/`） | `xcodebuild build-for-testing -project ios/RAI/RAI.xcodeproj -scheme RAI -destination 'generic/platform=iOS Simulator' CODE_SIGNING_ALLOWED=NO` |
| iOS 模拟器验收 | `scripts/local/test.sh simulator`（AppTests）、`simupload`（真实上传链路 → 本地 API/PG18）、`training-ui`（训练页端到端） |
| 日模型栈 / 读路径性能对比 | `scripts/local/test.sh modelperf`（`TestModelPerfRealistic`，观察 Worker `model_stack_execution` 的 `phases_ms`）或 `syncperf`；**禁止**经带 `-race` 的 `integration` 测耗时 |
| 模拟器手动联调 | `-tags integration,perfsim` 运行 `TestPerfSimulatorAcceptance`（通过控制文件模拟同步与测试） |
| 真机验收 | `python3 scripts/local/device.py ...`（使用 `.local/device.json` 独立状态，不搬迁或清除云端数据） |

**已知测试限制**：
- `UITests` 中仅 `SportStyleOfflineUITests` 与 `WorkoutSyncScreenUITests` 可独立运行；`ProductUITests` 与 `ModelStackLiveUITests` 当前缺少活跃本机驱动环境。

## 文档与交付规范

- 仅维护现役文档：`README.md`、`docs/ARCHITECTURE.md`（只写当前如何工作）、`docs/API.md`、`CHANGELOG.md`（每次部署一行：日期、镜像、迁移、active 模型栈、内容）、`contracts/openapi-v2.yaml` + `contracts/CHANGELOG.md`、`ios/RAI/README.md`，并与代码同步更新。
- 不再维护阶段证据文件或向根目录新增零散审查/报告文档；部署密钥与主机细节不写入文档。
- 文件存在、单测或 mock 通过不能替代真实 PG 集成、Xcode 构建、真机或线上部署验收；交付说明中必须如实写明**已验证项**与**未验证项**。
