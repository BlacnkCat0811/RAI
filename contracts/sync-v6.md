# RAI 同步协议 v6：RQrun 式原始序列一次打包

状态：实现合同。v6 只借 RQrun“单遍读取、按类型打包原始序列、一次上传”的原则，
不复制其字段名或身份规则。客户端提交 HealthKit 观察到的原始 Workout、标量序列、
series 分组和 route；服务端只解释已知字段，未知字段与坏点保留或跳过，不阻断整包。
运行时以 `GET /v2/handshake` 返回的 `workoutPayloadVersion=6`、
`workoutUUIDIngestVersion=1` 和实际限额为准。v6 是唯一支持的 Workout 同步协议；
v3/v4/v5 的构建器、解码器与兼容入口已删除，旧客户端必须升级。

Workout v6 支持自动同步和手动补传。自动同步先查询最近跑步的接收状态，晚到数据可随新快照上传。
HTTP 接收成功只确认对应原始字节已持久化，事实投影和分析由 Worker 执行。

## 1. 设计目标（历史差异说明）

RQrun 的打包过程是：读一次 Workout，按 series 循环，每个点只写 `heart_rate`、
`start_time`、`end_time`，追加到数组，顶层写一次设备/来源，最后序列化。它是单遍、
无状态、无映射、无基线的。v6 采用同样的数据流，但保留 RAI 自己的合同边界：

- **逐样本 UUID 不再上传**：服务端按投影后的内容判定是否为同一观测，补传改变数组顺序时不移动既有身份。
- **HealthKit 对象 UUID 只在顶层记录一次**：`workoutID` 是唯一上传的 HealthKit 对象
  标识。Workout 核心、活动分段、标量、series 父组与点、路线与轨迹点不携带对象 UUID，
  也不重复 `workoutID`。`datasetID`、`datasetEpoch`、`collectorEpoch` 是独立的会话身份字段。
- **逐样本 metadata / source 不再上传**：一个 Workout 只有一个顶层 `source`，所有
  投影事实继承它。混源（Watch + iPhone）不再逐样本区分来源。
- **不做 series 父 UUID 关联**：series 分组内嵌在 stream 中，父样本的 start/end/value
  就是组头；组头本身不再出现在 `samples` 数组里。
- **不做删除同步**：客户端不上传删除，服务端不根据快照缺席推断删除；删除能力只
  保留在服务端管理路径。
- **不携带 observation / coverage / completeness / 锚点 / CaptureManifest**：v6 是
  原始序列载荷，不是采集证明。

与 v4 相比，v6 去掉了逐样本的 `uuid`、`source`、`metadata`，以及 `sourceTable` /
`metadataTable` 索引表、顶层 `series` 和逐样本 `routeID`；顶层 `source` 与顶层
`metadata` 都保留。与 v5 相比，v6 去掉了逐样本 UUID、来源/元数据索引和 series 父
引用；时间增量、三元素点数组和顶层来源仍然保留。

## 2. 传输与协商

v6 只有一个接收入口：

- `POST /v2/sync/workout-ingests/{workoutID}`：每份不同的原始字节单独提交，200 表示该快照持久接收。
- `GET` 同路径及批量状态查询返回最近接收的快照状态，显式删除屏障优先。
- multipart 恰好一个 `file` part，`application/json`，或按握手 `bundleGzipPart`
  发送 `application/gzip`；
- wire body 上限 32 MiB + 64 KiB；decoded JSON 上限 32 MiB；gzip 文件上限 8 MiB；
  解压比上限 100:1 + 64 KiB 启动余量；
- UTF-8、重复对象键、深度 > 128 拒绝；未知顶层字段忽略并保留在原始载荷中；
- 同一 Workout UUID 的相同字节重放其 `acceptedAt`。若对应快照已被拒绝，返回
  409 及已记录的拒绝码。重放不增加提交代次或任务。
- POST 只将带有效 `acceptedAt` 的 `accepted` 回执视为成功。已有 Workout、没有接收行
  时返回 409 `workout_ingest_missing_receipt`；GET 的旧 `already_imported` 状态不代表
  本次原始字节已可靠接收。

GET 的 `commitRevision`、`analysisStatus` 与 `analysisJobIDs` 是接收提交那一刻的快照：
`analysisStatus=queued` 只表示提交时已入队分析任务，Worker 完成后该字段不会改变。
有任务 ID 时可通过 `/v2/jobs/{id}` 查看实时进度，通过 `/v2/workouts/{id}/detail` 查看已发布的运动指标。
上传流程无需轮询摄取状态来等待分析。

上传与重传规则（个人使用场景）：

- 每个 dataset 最多等待处理 200 份快照，待处理原文合计最多 512 MiB。
- 同一 UUID 的新快照可以在上一次仍为 `accepted` 时上传。Worker 按接收顺序处理，
  在事实事务中写入新观测与最终回执。新快照被拒绝时，早先的原文、回执和事实保留。
- Worker 遇到数据库抖动、超时等暂时性错误时按 5 秒、30 秒、5 分钟、1 小时、6 小时退避重试，
  每份快照最多领取六次（约 7 小时）。第六次仍失败，或第六次领取的租约到期且快照仍为 `accepted`，
  状态变为 `rejected`，错误码为 `processing_attempts_exhausted`。解析或语义错误立即 `rejected`。
- 重传同一份字节：因内容被拒的快照返回 409 及已记录的拒绝码；服务端处理失败的快照
  （`processing_attempts_exhausted`、`json_decode_timeout`）在待处理配额内重新排队，次数从零计，
  返回原接收回执。删除优先：已删除的 Workout 不会被重新排队。
  运维修复服务端后可用 `rai admin workout-ingests requeue --dataset <id> [--confirm]` 批量重新排队。
- 客户端在跑完约 1 分钟后自动上传新记录，在上传后约 30 分钟内再补传一次（幂等）；失败的
  单条请求按 1 s / 3 s / 8 s（尊重 `Retry-After`）最多重试三次。客户端用
  `POST /v2/sync/workout-ingests/status` 一次校准最多 200 条记录的服务端状态。

服务端无条件声明 `workoutPayloadVersion=6` 与 `workoutUUIDIngestVersion=1`；没有
版本协商、回退开关或旧协议构建器。客户端握手缺少这两个能力（或返回其他载荷版本）
时立即失败，绝不把 v6 字节发给其他协议，也绝不生成 v3/v4/v5 字节。

v6 字节仍遵循“原始载荷落库、服务端只解释已知字段、未知字段保留不丢”的 UUID
接收通道。`workoutUUIDIngestAccepting=false` 时新上传暂停（`workout_uuid_ingest_paused`），
已接收 UUID 的状态读取与重放不受影响。

已接收的原始 JSON 字节长期保存在 `workout_ingests.raw_json`，其 digest 始终来自原文。
`workout_imports.payload` 对新 v6 记录只保存服务端内部来源/事实身份投影，
不把原文强转 JSONB；未知扩展、超出后续数值解释范围的数值和 JSONB 不支持的
字符串转义仍完整保留在原文，不阻断其他已知事实。该内部投影不是上传线格式。
读取既有 v6 JSONB 历史时也不按旧 observation 类型解释扩展。

## 3. 线格式

### 3.1 顶层包

```json
{
  "protocolVersion": 6,
  "datasetID": "<uuid>",
  "datasetEpoch": "<uuid>",
  "collectorEpoch": "<uuid>",
  "workoutID": "<HKWorkout.uuid>",
  "startUs": 1790000000000000,
  "endUs": 1790003600000000,
  "source": {
    "bundleID": "com.apple.health",
    "name": "Apple Watch",
    "version": "11.0",
    "productType": "Watch7,1",
    "operatingSystemVersion": "11.0",
    "device": { "manufacturer": "Apple", "model": "Watch" }
  },
  "metadata": { "HKTimeZone": "Asia/Shanghai" },
  "workout": {
    "activityType": 37,
    "durationUs": 1800000000,
    "totalDistance": { "value": 8000.0, "unit": "m" }
  },
  "streams": [ ... ],
  "routes": [ ... ]
}
```

必填：`protocolVersion`、`datasetID`、`datasetEpoch`、`collectorEpoch`、
`workoutID`、`startUs`、`endUs`、`source`、`workout`。`metadata`、`streams`、
`routes` 可省略；省略等同于空。所有时间是 UTC 微秒。

`source` 必须是合法的 HealthKit 来源描述符，且按冻结的
`rai.workout.source_policy.apple_watch_only/v1` 分类为 `apple_watch`。被排除或无法
分类的 Workout 整包拒绝（`source_policy_excluded` / `source_policy_pending`）。

`workout` 至少包含合法的 `activityType` 与 `durationUs`；未知字段保留在原始载荷中。
可选 `activities` 保留分段的时间、时长、configuration、统计和事件，但不携带 `uuid`。
服务端按原数组下标生成活动的内部身份；额外传入的活动 `uuid` 仅保留在原文，不参与投影。

#### 3.1.1 顶层 `metadata`

线格式上 `metadata` 可以省略，但对 iOS 采集的 Apple Watch 跑步它是分析必填。服务端
`workoutfeatures` 的 environment 投影只从这里读室内/室外与天气（`HKIndoorWorkout`、
`HKWeatherTemperature`、`HKWeatherHumidity`）。省略不是“暂时缺省”：它让
`environment.state` 变成 `missing`，随后 load、performance、CS、endurance、VO2 全部
按 `environment_unknown` 降级。每份成功接收的字节是该快照的权威副本，
事后重新读取或服务端补写都无法恢复，因此客户端必须上传。

- 允许的 key 由 `contracts/workout-metadata-registry-v2.md` 的 workout scope 决定。
- 数量型 key 写作 `{ "value": <number>, "unit": "<registry unit>" }`；文本与布尔是标量。
- 客户端 fail-open：未登记的 key 以 JSON-safe 形式照原样带上，不阻断整包（与逐样本/活动
  metadata 的既有处理和本节“未知字段不拒绝整包”一致）。登记过的 key 一律按 registry 类型
  编码，未知 key 不会被丢弃也不影响 environment 投影。
- 服务端 `projectMetadata` 只保留可 JSON 投影的值，其余静默丢弃，不因此拒绝整包。
- 共享黄金向量：`contracts/fixtures/workout-bundle-v6-metadata.json`。iOS 的编码结果与
  服务端的投影/分析结果都对着它断言。

### 3.2 标量 stream

```json
{
  "type": "HKQuantityTypeIdentifierHeartRate",
  "unit": "count/min",
  "status": "complete",
  "error": null,
  "samples": [
    [0, 1000000, 120],
    [1000000, 2000000, 121]
  ]
}
```

- `type` 必填，必须是服务端 `units` 表中的已知类型，且不能是
  `HKWorkoutTypeIdentifier`；同一类型只投影第一个 stream。
- `unit` 可选；提供时必须与 `type` 的 canonical unit 完全一致。
- `samples` 是 `[startDeltaUs, endDeltaUs, value]` 三元素数组，相对顶层 `startUs`。
  `start <= end`，`value` 必须是有限数。
- `status` / `error` 是客户端诊断字段，服务端按原样保留在原始载荷中；v6 不据此
  伪造完整性或阻止投影。
- `series` 与 `samples` 可在同一 stream 中同时出现；标量类型通常只填 `samples`。

### 3.3 series 分组

```json
{
  "type": "HKQuantityTypeIdentifierRunningPower",
  "unit": "W",
  "status": "complete",
  "error": null,
  "samples": [],
  "series": [
    {
      "startDeltaUs": 2000000,
      "endDeltaUs": 3000000,
      "value": 250,
      "points": [
        [2100000, 2500000, 260],
        [2600000, 2900000, 240]
      ]
    }
  ]
}
```

- 每个组对应 HealthKit 的一个多值 quantity 父样本。组头的 start/end/value 就是
  父样本自己的起止与聚合值；服务端不自行编造组头。
- `points` 是组内 series 观察值，三元素数组格式与标量样本相同。每个点必须落在
  父组 `[startDeltaUs, endDeltaUs]` 范围内。
- 组头本身投影为一条 `health_samples` 事实，其身份使用 `series` 种类；points
  作为该样本的 series 点保存。组头不会重复出现在 `samples` 中。
- 空组不投影；组头非有限或点越界只跳过该组/该点，并在客户端诊断中记录。

### 3.4 routes

```json
{
  "routes": [
    {
      "points": [
        [0, 31.2, 121.4],
        [4000000, 31.2001, 121.4001, 10.0, null, null, 3.0, 90.0]
      ]
    }
  ]
}
```

- 每个 route 只有 `points`，没有 `routeID`、`source` 或 `workoutID`；服务端按数组
  下标生成 route 身份，并继承顶层 source。
- 点数组为 3..8 元素：
  `[recordedAtDeltaUs, latitude, longitude, altitude?, horizontalAccuracy?,
  verticalAccuracy?, speed?, course?]`。尾部不可用值可省略；中间不可用值写
  `null`。经纬度必须有限；可选值出现时必须有限。
- 空 route 不投影。室内或没有路线的 Workout 上传空 `routes`/省略 `routes` 是合法的；
  但客户端已经开始读取路线后发生错误或中断，必须让该 Workout 上传失败，不得用空
  `routes` 掩盖读取缺失。

## 4. 服务端投影与事实身份

服务端把每个 stream 的 `samples`、每个 series 组头和每个 route 投影为普通 RAI
事实，仍然经过来源分类、UUID 冲突检查、根删除屏障、变更日志、分析待办和事务内
回执。未知字段、未知 stream、错误 unit 和坏点保留在原始载荷中，不阻断整包。

迁移 73 后，新样本、完整序列和路线使用 UUIDv8。键包含数据集、Workout、事实种类、投影后的
观测内容及其在相同内容中的出现次数。样本键含采样类型、来源、起止时间、单位和数值或分类；
完整序列额外含有序点块哈希，路线含来源和有序点块哈希。活动分段沿用数组下标生成的 UUIDv5。
已经投影的同内容旧事实沿用原 UUID。快照缺席不会删除事实。Workout 和子事实的删除屏障继续生效。

## 5. 限额与错误

### 5.1 限额

| 项目 | 上限 | 超限结果 |
| --- | --- | --- |
| `samples + series 组数`（逐 stream 累计，含被跳过条目） | 50,000 | 413 `bundle_too_large` |
| series 点数（逐 stream 累计，含被跳过点） | 1,000,000 | 413 `bundle_too_large` |
| routes 数 | 16 | 413 `bundle_too_large` |
| route 点数（全部 route 累计） | 1,000,000 | 413 `bundle_too_large` |
| 解压后 JSON | 32 MiB | 413 `bundle_too_large` |
| multipart wire body | 32 MiB + 64 KiB | 413 `bundle_too_large` |
| gzip part | 8 MiB | 413 `bundle_too_large` |

超限必须整包失败，不得静默截断。

### 5.2 硬错误

整包拒绝，原始字节不入库或按既有接收通道语义处理：

- `protocolVersion` 缺失/不是 6 → 422 `unsupported_payload`（入口分发可能返回
  `unsupported_protocol`）；
- `datasetID`、`datasetEpoch`、`collectorEpoch`、`workoutID` 缺失或非法 → 422；
- `startUs > endUs` 或时间越界 → 422；
- `source` 非法 → 422；来源策略排除 → 422 `source_policy_excluded`；
- `workout` 核心非法 → 422 `invalid_workout`；
- UTF-8 非法、重复对象键、嵌套 > 128 → 422；
- 超过 5.1 任一限额 → 413 `bundle_too_large`。

### 5.3 软跳过

以下条目被跳过，其余事实继续投影：

- 未知 stream `type`、`HKWorkoutTypeIdentifier`、重复类型；
- 与 canonical unit 不一致的 `unit`；
- 非法 sample 三元组、非有限值、倒置时间；
- 空 series 组、越过父组范围的点、非有限父值；
- 非法 route 点、空 route；
- 未知顶层字段（保留在原始载荷中，不报错）。

客户端可在 `status=partial` 和 `error` 中记录本端跳过的坏点/坏组；这些诊断不改变
服务端对已知字段的解释。查询级失败（已开始的类型读取报错、route 读取中断、超过
限额）不是软跳过：该 Workout 不上传，客户端报告失败原因。

## 6. 来源、混源与删除

- 一个 Workout 只有一个顶层 `source`，所有标量样本、series 组头和 route 都继承它。
  v6 不区分“Watch 记录的心率”和“iPhone 记录的心率”，也不上传逐样本来源。
- Workout 顶层来源必须通过冻结策略；混源子事实不改变根 Workout 的准入门槛。
- v6 不上传 sample/route 删除，服务端不根据缺失条目推断删除。
- 根 Workout 删除仍优先：删除屏障、tombstone 和管理删除路径保持既有语义；v6
  重放不能复活已删除 UUID。
- 服务端删除接口只供管理路径使用；客户端没有删除上传，旧上传也不能复活已删除 UUID。

## 7. 客户端构建与上传规则（iOS）

- 启动、回前台和 Workout 观察者唤醒时，可按第 2 节的策略自动上传最近记录；历史补传由用户发起。
- 使用握手能力协商并发和 gzip。每条记录独立读取、构建、上传与记录回执，已交给系统的后台传输可跨进程完成。
- 历史列表按开始时间分页，边界时间相同的记录全部纳入同页（因此页数可超过请求
  条数）；下一页只查询更早的开始时间，不按结束时间筛选。
- 每个 Workout 只读一次 `HKWorkout`；顶层 source 只取一次。
- `HKWorkout.uuid` 只序列化为顶层 `workoutID`；`HKWorkoutActivity.uuid`、样本 UUID、
  series 父 UUID 和路线 UUID 均不序列化，明细也不重复写入 Workout UUID。活动只保留
  时间、时长、configuration、统计、事件与 metadata。
- 先用既有 `WorkoutSourcePolicy` 做来源门禁；被排除或被判定 pending 的 Workout
  不进行任何 quantity/series/route 读取，直接记录该条失败原因。
- 标量类型各执行一次 sample 查询，输出三元素数组。
- series 类型各执行一次 `HKQuantitySeriesSampleQueryDescriptor`（含父样本），在内存中
  按父 UUID 分组；父 UUID 只作内存键，绝不序列化。组头取父样本自己的 start/end/
  quantity。当前 series 类型至少包括 RunningPower、RunningGroundContactTime、
  RunningStrideLength、RunningVerticalOscillation；RunningSpeed 按既有 fixture
  保持标量。
- 路线读取一次；室内或没有路线的 Workout 允许空 `routes`。
- 顶层 `metadata` 用 `Normalizer.rawMetadata(workout.metadata, scope: .workout)` 编码：
  登记 key 走 registry 类型化编码（数量写作 `{value, unit}`），未登记 key 以 JSON-safe
  形式保留、不阻断上传；空 metadata 不写该字段（省略等同空）。不使用会抛
  `metadata_requires_review` 的 `workoutMetadata`：一个陌生 key 不应让整条记录传不上去。
- 每类样本批量读取，样本明细省略 UUID、来源和元数据。
- 排序确定：streams 按 type；samples 按 start/end/value；series 组按 start/end/
  value；组内点与 route 点按 start/end。相同输入得到相同字节；确定性用于服务端事实
  身份稳定和测试，不是客户端重试复用字节的依赖。
- 已开始的任一 metric 查询报错、route 读取报错/中断或任一限额超限，该 Workout 本轮
  失败，不上传部分结果；未知字段、未知 stream、已知坏点仍按第 3、5 节处理。合法空
  stream、室内无路线可以上传。
- 选择 gzip 或明文之后，把 multipart 原文和请求身份保存到上传日志。网络重试及回到前台后的恢复复用同一字节。
  重新读取 HealthKit 后得到不同原文时，服务端把它作为新的快照。
- HTTP 200 表示该快照持久接收。自动状态核对可查到 Worker 的最终投影状态，训练结果通过分析读取接口获取。
- 不生成 sample/route/Workout 删除；客户端没有删除上传。

## 8. 硬切与旧状态处理

- 服务端只解码 `protocolVersion=6`；v3/v4/v5 解码器、旧 bundle 入口和
  `RAI_WORKOUT_PAYLOAD_V6` 开关均已删除。
- iOS 只构建 v6；握手不满足 v6 能力时以 `unsupported_handshake` 失败。
- 迁移 73 保留当前能够读取的原始字节和接收回执。此前已经覆盖的原文无法从事实投影还原。
  已有的同内容子事实继续使用迁移前的 UUID，旧删除屏障仍然生效。
- 日常事实/VO2 是独立协议；`workout-sync-completeness` 已于 2026-11-10 下线，不属于 Workout
  v6 载荷，也不恢复客户端删除或快照缺失推断。

## 9. 验收与测试入口

- 服务端单元测试：`apps/server/internal/syncing/workout_bundle_v6_test.go`；顶层
  metadata 的跨语言契约（客户端夹具字节 → 解码 → environment 投影）：
  `apps/server/internal/syncing/workout_bundle_v6_metadata_test.go`；
  HTTP 能力与入口测试：`apps/server/internal/httpapi/workout_ingest_test.go`；
  真实隔离 PostgreSQL 集成测试：`apps/server/integration/workout_ingest_v6_test.go`。
- iOS SwiftPM：`ios/RAI/Tests/SyncCoreTests/WorkoutBundleV6Tests.swift` 与
  `ios/RAI/Tests/SyncCoreTests/WorkoutIngestTests.swift`（前台单次 POST、gzip/明文
  回退、回执校验、无状态查询/重试）；
- App XCTest：`ios/RAI/AppTests/RawStreamSyncEngineTests.swift`；
- 本机入口：`scripts/local/test.sh swift` 与 `scripts/local/test.sh simulator`。
- 全部测试只使用合成数据；不得读取生产数据库、真实健康值或凭证，不得自动部署。
