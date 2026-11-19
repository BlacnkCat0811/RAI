# RAI 工程约定

本目录是按《RAI-Go-PostgreSQL架构重设计与实施方案》新建的独立工程。`../running` 仅为旧系统参考，未经用户另行要求不得修改它。

- 原生 iOS、只读 HealthKit、WorkoutKit 排程独立授权；不增加 Web、Watch 或桌面客户端。
  - 已定调（2026-11-18）：允许用 WorkoutKit 把跑步能力测试推到 Apple Watch（iOS 上用系统预览 `workoutPreview` 由用户添加到手表；`openInWorkoutApp()` 仅 watchOS 可用；读 `HKWorkout.workoutPlan` 识别），后期训练计划也会排课到手表。WorkoutKit 只放在 `ios/RAI/App/Watch/`；`WorkoutScheduler` 日程排程由训练计划排课方案放开并单独授权；推送通知、HealthKit 写入仍禁止。产品边界门禁随实施修改，详见《RAI-跑步能力测试功能设计与实施方案-2026-11-18》第 6 节。
- 后端 Go 模块化单体、PostgreSQL 18、pgx/v5、sqlc；API 与 Worker 同镜像。
- 原始事实、删除屏障、提交日志、分析待办及最终回执必须在同一事务提交。dataset 行锁产生提交顺序；禁止用 sequence 当下载水位。
- 同步按“原始载荷落库、服务端只解释已知字段、未知字段保留不丢”执行：客户端原始 JSON 字节原样入库，服务端只把已知字段投影为事实；无法解释的字段、流、样本、点留在原始载荷中，不阻断整包。上传不可变、重试返回原回执。
- 不做删除同步：v4 客户端不上传删除，服务端不根据快照缺席推断删除；既有删除能力仅保留给 v3 与管理路径，删除优先且旧上传不得复活 UUID。
  - 例外：日常健康 `daily-facts`（HRV、静息心率、睡眠）继续上传 HealthKit 锚点查询返回的 `deletedObjects`，服务端照常写墓碑并隐藏对应事实。恢复模型不得因窗口内存在墓碑就整体阻断出分（删除后的事实本就不参与计算），墓碑只用于审计、输入哈希和影响评估日的置信度。
- 同步不得依赖备份、恢复、迁移、全库摘要或全量重算。管理工具不可被 application/httpapi 导入。
- 仅用合成数据测试。不得读取生产数据库、记录健康值或提交凭证。不得自动部署、切换旧入口或迁移真实数据。
- 修改后运行受影响 Go 测试；涉及 SQL/事务的改动再跑一次真实隔离 PostgreSQL 集成测试。完成阶段运行 `go test -race ./...`、`go vet ./...` 和依赖边界检查。
- 开发、回归、性能测试统一在本机 Mac 执行，也可以使用 fnOS/N100、SSH 远端测试入口或远端测试数据库。日常用 `scripts/local/test.sh quick`、`swift` 和定向测试缩短反馈；`swift` 只覆盖 Swift 包（`Sources/`），改动 iOS `App/` 时另需用 `xcodebuild` 编译 App 目标；`gate` 执行原有 Go race/vet/边界完成门禁，并固定运行 admin 迁移集成测试（真实隔离 PostgreSQL 18）；SQL/事务改动另加受影响的真实隔离 PG 集成测试；需要全量集成回归时用 `full`。不能用 quick 替代完成门禁，也不必每次迭代重跑完整真机历史。真机验收后端同样在本机；新本机验收使用独立状态，不搬迁或清除原云端验收数据。
- 模拟器验收用 `scripts/local/test.sh simulator`（App XCTest）和 `training-ui`（训练页 → 本机 API/Worker → 隔离 PG 18）。`e2e` 目前无效：它调用的两个 Go 测试已删除，报 PASS 但不测试任何内容，不能作为验收依据。需要手动操作 App 时，用 `-tags integration,perfsim` 的 `TestPerfSimulatorAcceptance`（合成数据、隔离数据库、真实 API 与 Worker，通过控制文件模拟同步）配合模拟器。
- 涉及日模型栈或读接口性能的改动，用 `scripts/local/test.sh modelperf`（`-tags integration,modelperf` 的 `TestModelPerfRealistic`，约 120 次含速度、路线、功率、步频的合成跑步，约 11 分钟）对比改动前后耗时；不要经 `integration` 档运行：它强制 `-race`，日计算会超过连接池 5 秒的 `idle_in_transaction_session_timeout` 而断连；旧的 `TestModelOptimizationResources` 只有心率数据，不代表真实负载。Worker 日志 `model_stack_execution` 的 `phases_ms` 记录各阶段耗时，用于定位瓶颈。
- 个人自用项目，不再维护阶段证据文件：文档只保留 `README.md`、`docs/ARCHITECTURE.md`（只写现在怎么工作）、`docs/API.md`、`CHANGELOG.md`（每次部署一行：日期、镜像、迁移、active 模型栈、内容）以及 `contracts/`（`openapi-v2.yaml` 与记录合同变更的 `contracts/CHANGELOG.md`，接口变化时同步更新），并与代码同步更新；部署细节不写进文档；`docs/archive/`、`scripts/archive/` 为历史资料，根目录 `RAI-*方案.md` 为原方案原文，均只读。文件存在或 mock 通过不能替代数据库、真机、部署验收，未验证的部分在交付说明里如实写明。
- 保留原方案原文。尚未实现的接口/算法不得伪装成功，Worker 不能假装完成分析。
