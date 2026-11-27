# API 清单（以 `apps/server/internal/httpapi/server.go` 为准）

机器可读契约：`contracts/openapi-v2.yaml`；同步载荷格式：`contracts/sync-v6.md`。
已注册的 `/v2/` 接口需要 `Authorization: Bearer <设备令牌>`。设备令牌可以是登记设备时生成的随机令牌，也可以是服务端配置的固定令牌（`RAI_DEVICE_TOKEN[_FILE]`）：固定令牌每次请求都解析为最新创建、未停用的数据集（真实数据集优先于合成测试数据集）的采集设备，没有这样的数据集时返回 `409 no_active_dataset`。未知路径直接返回 404。

## 健康检查
`GET /livez` `/health` `/readyz` `/ready`

## 同步
- `GET /v2/handshake` — 身份、数据集周期与能力
- `POST /v2/sync/workout-ingests/{uuid}` — 上传一条 protocol-6 Workout（multipart `file`，gzip 或明文 JSON）
  - 每份不同原文单独排队，补齐新样本时不用等上一份完成。相同字节按 SHA-256 查找原快照。因内容被拒的快照返回 409 及已记录的拒绝码；服务端处理失败（`processing_attempts_exhausted`、`json_decode_timeout`）的快照在配额内重新排队并返回原接收回执；待处理和已提交的快照重放原接收回执。
  - 每个数据集的待处理配额为 200 份快照和 512 MiB 原文。完成处理会释放这一配额，历史原文长期保留，显式 Workout 删除时由墓碑清除。
- `GET /v2/sync/workout-ingests/{uuid}` — 最近接收的快照状态，另带整条 Workout 的 `imported`
  - `ingestStatus`、`errorCode` 等只描述最近一份快照；`imported` 表示这条 Workout 的事实已在服务端（任一快照已提交或旧协议已导入），
    之后的补传快照排队或被拒都不改变它，删除时为 `false`。
  - Worker 每份快照最多尝试六次（瞬态失败后等 5 秒、30 秒、5 分钟、1 小时、6 小时）。用尽后状态为 `rejected`，错误码为 `processing_attempts_exhausted`，原样重传即可重新排队。
- `POST /v2/sync/workout-ingests/status` — 批量状态，body `{"workoutIDs":[…≤200]}`，返回 `items`（含 `not_found`），
  每项同样带 `imported`
- `POST /v2/sync/daily-facts` / `GET /v2/sync/daily-facts/coverage` — HRV、静息心率、睡眠；每页新增+删除合计不超过握手
  `capabilities.dailyMaxChanges`（schema 54 起为 500，此前 128），请求体不超过 512 KiB。客户端保存最近一次握手的值，
  未握手时按 128 分页。删除（`deletedUUIDs`）照常上传并写墓碑，是“不做删除同步”的例外。
  握手 `dailyFactsMaxVersion=2` 时可发送扩展载荷。服务端原样保存请求，只投影可解释的字段和样本，
  未知睡眠阶段保留在原始页中。版本 1 已暂存页按原请求重试，两个版本共用流指纹与版本 1 回执。
  前向流首页回看不超过 180 天。握手 `dailyHistoryVersion=1` 时，静息心率（`dailyHistoryTypes`）还可走一条历史流：
  请求带 `queryEndUs`，窗口 `[bootstrapStartUs, queryEndUs]` 固定，指纹 `daily-history-v1|类型|起点|终点`，查询跨度不超过
  `dailyHistoryLookbackDays`（430）天，与首次查询或上传时间无关，事实 `startUs` 不得晚于 `queryEndUs`；其他类型 422 `unsupported_type`，续页窗口变化 409
  `stream_identity_conflict`。历史流不计入 coverage 读取和恢复覆盖判断
- `POST /v2/sync/vo2max-facts` / `GET /v2/sync/vo2max-facts/coverage` — 外部 VO₂。握手
  `vo2maxRawExtensions=true` 表示服务端逐字节保存原始页，元数据只投影登记字段。新页的 `deletedUUIDs`
  为空，旧版已暂存页按原字节重试，其删除 UUID 仅保留在原文。
- 上传并发：同一设备同时最多两个 Workout 上传和一个日常健康（daily / VO2）上传，分别由握手
  `limits.workoutUploads=2` / `healthUploads=1` 公告；超过各自额度返回 `429 device_upload_capacity_exceeded`。
  进程内总并发由 `limits.processUploads=3` 限制。iOS 对旧服务端缺失 `workoutUploads` 时退回单路上传
- `GET /v2/sync/changes` — 变更通知（能力位 `changefeed=false`）
- `POST /v2/model-inputs/{kind}`、`POST /v2/model-inputs/{id}/revocations` — 个人参考值与目标
  （App 使用 `hr-references`、`sleep-targets`、`vo2max-source-selections`、`workout-efforts`；`trimp-parameters` 仍接受但 App 已不再写入）
  - `vo2max-source-selections` 的 `kind=vo2max_source_selection`，schema 为 `rai.vo2max.source_selection/1`。
    `payload` 包含列表返回的 `sourceEpoch` 和布尔值 `revoked`。用 `revoked=false` 选择来源，撤回时用 `revoked=true` 并在 `supersedesId` 填入原选择 ID。
    重试同一输入会返回原回执。
  - 请求体超过上限（模型输入 65536 字节、撤销 4096 字节）返回 `413 model_input_too_large`；请求体读取中断（连接断开或重置）返回 `400 body_read_failed`，属于可重试的传输错误，客户端保留原字节重试，不当作内容被拒。
  - `workout-efforts` 的 `mode` 为 `race` / `threshold_test` / `speed_test` / `sprint_test` / `maximal_time_trial` /
    `controlled_threshold`（旧值 `maximal_supported` 按 `race` 读取），须 `userConfirmed=true`；撤销用 `revocations`。
    可选 `segment{startOffsetSeconds,durationSeconds,protocol}`（整数秒，自 Workout 开始；`protocol` 为 `rai.tt30/1`（仅
    `maximal_time_trial`，1680–1920 秒）、`rai.controlled25/1`（仅 `controlled_threshold`，1380–1620 秒）或 `user_defined/1`（≥60 秒））；
    `maximal_time_trial`／`controlled_threshold` 必须带主段；`rai.speed6/1`（仅 `speed_test`，330–390 秒）。主段数字按 JSON 数值校验。测试类标注只按主段计成绩，`race` 无主段时按整次记录。
    30 分钟计时跑有实跑分段时，提交范围必须对齐已完成的主段（约 30 分钟，边界精度容差 2 秒）。无可识别分段时，用户核对实际主段后在 `segment` 附 `confirmedActualBounds: true`。
    主段提前结束、边界不符或未确认时分别返回 `422 tt30_main_incomplete`、`tt30_main_bounds_mismatch`、`tt30_main_unconfirmed`。
    同一输入 ID 重试返回原回执；不同 ID 重复确认当前标注返回 `409 workout_effort_already_confirmed`。每次运动取最新标注，撤销后以普通跑处理。
    标注只改变模型输入，不修改 HealthKit 事实
  - `hr-references` 的 `method` 新增 `age_estimated`：仅在用户显式选择“暂用年龄估计”时提交，跑力据此一律为有限、敏感性范围加宽

## 读取
- 运动：`GET /v2/workouts`、`/v2/workouts/{id}`、`/detail`、`/series`、`/freshness`、`/pace-analysis`
  - 运动摘要在记录了室内属性时返回布尔字段 `indoor`，户外记录为 `false`。
  - `GET /v2/workouts?fromUs=&toUs=`（OpenAPI 1.19.0）：一次返回开始时间在 `[fromUs,toUs)` 的全部运动（新到旧，`next` 为空），不能与 `before`／`limit` 混用；
    窗口 ≤45 天且 ≤200 次运动，否则 422 `invalid_statistics_window`／`statistics_window_too_large`。未支持窗口读取的服务端返回 422 `invalid_product_query`。
  - `GET /v2/workouts/distance-distributions?fromUs=&toUs=`（OpenAPI 1.18.0）：返回 `{items:[{workoutID,status,distanceDistribution}]}`，
    覆盖开始时间在 `[fromUs,toUs)` 的每次跑步，`distanceDistribution` 与 `/detail` 相同；`status` 为 `available`／`unavailable`（无可分距离）／`failed`
    （该次跑步自身事实无法读取）。两处距离分区优先使用该次跑步的已发布心率参考。旧记录没有参考证据时才采用训练开始时有效且完整的 v2 设置。窗口 ≤45 天且 ≤200 次跑步，否则 422 `invalid_statistics_window`／`statistics_window_too_large`。只读，结果按全部输入为键缓存在服务端内存。
  - `/freshness` 用存储计数计算，结果语义不变，适合轮询。
  - `/detail` 的心率覆盖及分析卡速度覆盖使用有效连续支持（包含受限插值），不使用瞬时样本数量除以秒数。优先取已发布特征的 `reconstructedCoverage`（活动时间口径，保留暂停、来源冲突和异常过滤）；`observedCoverage` 保留为原始区间观测语义。旧详情无特征时，心率显示按相邻有效瞬时点间隔 ≤15 秒计连续支持，不外推首尾、不跨越长断点；旧心率分区按线性插值的区间边界累计。此修复不修改原始载荷或模型版本，也不自动发布、部署或重算。
  - `/detail` 新增可选 `distanceDistribution`（`policyVersion=distance-zones/v1`），由原始速度／心率时间区间积分距离，
    独立于模型发布与旧 `zoneSummary` 的时长占比。返回 `totalDistanceMeters`、`pace`、`heartRate`（各项 `zone` / `distanceMeters`）、
    `paceUnknownMeters`、`heartRateUnknownMeters`、`heartRateProfileID` 与 `reasonCodes`。
    配速固定为 `<4:00`、`[4:00,5:00)`、`[5:00,6:00)`、`[6:00,7:00)`、`≥7:00 min/km`，
    对应 `under_4`、`4_to_5`、`5_to_6`、`6_to_7`、`over_7`；心率按训练开始时有效的个人 HRR 参数分为
    `<60%`、`[60%,70%)`、`[70%,80%)`、`[80%,90%)`、`≥90%`，不回退到当前参数。
    重复观测只计一次，冲突、暂停和缺失区间不归类；积分超过记录总距离时统一缩小，少于总距离时不放大补齐。
    旧服务未提供该字段或分区读取失败时，客户端保留总跑量，将相应距离列为未分类。
  - `/detail` 的 `zoneSummary` 配速区间使用 `paceZonePolicyVersion=pace-zones/2`，按个人跑力 Z1–Z6 划分。
    边界来自运动开始日之前 7 个本地日内最近一次干净发布的跑力状态，回显 `paceZoneProfileDate`、
    `paceZonePublicationID`（发布 run ID）、`paceZoneContentHash`；不使用当天或之后的状态。
    历史日期使用当前有效发布，重新分析历史可能改变旧训练分区，并非训练开始时已知信息的冻结快照。
    `paceZones` 回显各区快／慢端（秒/公里）与 `support`；Z1 慢端及可分类 Z6 快端开放。
    `supported` 可直接描述，`estimated` / `limited` / `prior_based` 标注估计；其他支持状态不分类，边界置 null。
    五个内部速度边界须严格递增，可分类区间慢端须与前一快端一致，缺失或冲突不通过排序修补。
    速度使用完整原始事实和 sealed series，经现有 `workoutfeatures.BuildSignal` 统一处理：同来源、同活动段内
    相邻瞬时点间隔 ≤15 秒可线性插值，不外推首尾、不跨暂停、长断点、来源切换或冲突；异常值与来源策略同特征基础。
    线性速度穿过边界时精确拆段，分别积分时长和距离。使用实际速度，不做坡度修正；不使用展示抽样点。
    `paceAnalyzableSeconds` 为有效活动时长，`paceClassifiedSeconds` 为成功分类时长，`paceUnknownSeconds` 为两者之差；
    `paceCoverage` 为已分类／可分析时长。`paceExposure.fraction` 以已分类时长为分母；各项含时长与速度积分距离。
    `paceObservedSeconds` / `paceReconstructedSeconds` 分别为有效原始区间／插值速度支持时长（在区间证据过滤前），
    因证据不足未分类的速度支持仍计入这两项；尚未评估速度（如缺少个人边界）时省略这两项。距离不放大补齐 HealthKit 总距离。
    `paceZoneStatus`：`available`、`threshold_pace_unavailable`（训练前无发布）、`profile_expired`、
    `zone_anchor_conflict`、`speed_unavailable`、`zone_evidence_insufficient`（有效速度均落在不可分类区间）、
    `timing_unavailable`（暂停／时长不确定，可分析时长为 0）、`input_unavailable`（分析输入不可读或超限）。
    非 `available` 时 `paceExposure` 为空。配速分区独立于当天分析与心率发布；未发布分析的 `zoneSummary` 心率／刺激字段保持空或未分类。
    iOS 显示零暴露区间、证据不足的“—”；跑步详情不展示未分类时长、速度积分距离或刺激类型卡片。旧服务缺字段时显示可用信息或刷新提示。
  - `GET /v2/workouts/running-statistics?fromUs=&toUs=`（OpenAPI 1.26.0）在同一只读快照里返回开始时间在 `[fromUs,toUs)` 的跑步（从旧到新）。
    窗口 ≤45 天且 ≤200 次跑步。每条包含距离、时长、active 模型栈已发布的负荷和运动平均心率。五区里程取当次跑步的 `fiveZoneReview`，
    优先用可用发布，缺发布时使用同版回放。`paceZones` 列出 Z1–Z5 的积分距离，缺可用五区时为空。缺距离、负荷或心率时相应字段为 null。
  - iOS 按 overview 的数据集时区，用自然周、自然月、自然年和开始时间归类，周一为周起点。周／月图按日，年图按月，
    可切换距离、时间和负荷。年统计分月请求；遇到请求时限或条数上限时拆分窗口。占比按已分区里程计算，主要区间为其中里程最多的一档，
    周期平均心率按有心率的跑步时长加权。旧服务使用跑步列表显示距离、时间与已发布负荷，个人五区与平均心率显示为缺值。
- 分析：`GET /v2/analysis/parameters`、`/vo2max-sources`、`/athlete`、`/athlete/history`、`/athlete/diagnostics`、
  `/running-fitness/current`、`/running-fitness/history`、`/running-fitness/evidence`；`POST /running-fitness/reanalyses`、
  `GET /running-fitness/reanalyses/{operationID}`（见下方“跑力”）
  （旧链路的 `/v2/analysis/state`、`/history`、`/workouts/{id}` 已删除，返回 404）
  - 运动列表的 `metrics` 只含 active stack 的 `workout_load`（单位 `RAI_AU`，`details.qualityTier`/`method`）；尚未产出结果时 `analysisStatus=pending`；当前事实代次的单条输入分析失败时为 `failed`，已发布为 `published`；没有负荷且早于模型栈重算范围（365 天）的跑步为 `outside_analysis_window`，不会再记录负荷，详情同样返回该值。失败不会作为等待状态展示，也不覆盖原始记录；成功重新分析会清除失败状态
  - 训练回执的 `analysisStatus=queued` 表示 v2 日模型栈已失效待算，`analysisJobIDs` 为空
  - `/running-fitness/evidence` 的可选 `usedForFit=true` 标记实际进入拟合的比赛或测试。
  - `/parameters` 返回 `parameters`（旧 TRIMP 参数）、`hrReference`（当前生效的 `hr_reference`，用户本人录入值）与 `observedMaxHR`（近一年跑步持续 15 秒心率峰值候选，含 `value`、`date`、`observedAt`、`workoutID`、`policyVersion=rai.hr_suggestions/1`，仅作建议）
  - `/vo2max-sources` 按稳定来源归组近 365 天最新的最多 2000 条 VO₂ 事实。每组返回最近一条事实的 `sourceEpoch`，用于提交来源选择。
    没有显式选择时，外部 VO₂ 模型自动使用最近记录的 Apple 来源（原因码 `source_auto_selected`）。同一时刻有多个来源时需要显式选择。
  - `/athlete/diagnostics` 返回 active 模型栈的 `rai.athlete_diagnostics/1`，包含已发布的耐久性、有氧效率、临界速度和负荷回稳诊断。
    没有已发布诊断时 `items` 为空，未激活产品模型时返回 `409 not_product_activated`。
  - `/athlete` 服务端只计算 schema4。`schemaVersion=rai.athlete_model/4`（当前 App）返回完整快照；不带参数（schema2）或
    `/2`、`/3`（旧 App）返回从 schema4 投影出的旧 schema：schema3 去掉 `runningFitness`；schema2 再去掉 `sessionRecovery`／`loadFocus`，
    恢复与准备度只在 `mode=complete` 时保留数值，估计值改为 `model_update_required`（旧契约表达不了估计）。其余指标照常有值，
    旧 App 不会整页空白。其他取值、重复或多余参数返回 `422 invalid_athlete_query`
  - schema4（跑力 v1 栈）新增 `runningFitness` 指标（`modelVersion=rai.running_fitness/v1`，`mappingVersion=rai.product_metric_mapping/4`，
    `mode` 为阶段 `initial`/`preliminary`/`established`/`race_only`/`insufficient_evidence`/`conflict`）；旧 `runningAbility` 槽位保留可解码，
    但在任何栈上都只返回 `model_update_required`、`value=null`（旧 v60 跑力已退出运行链路，旧栈的旧跑力产物只作审计行保留）
  - 快照另含 `sessionRecovery`（`remainingHours`/`range`/`readyAfter`/`overflow`/`scope`，估计的下次高强度前恢复时间）
    与 `loadFocus`（7/28 天 `windows`：`lowAerobicAU`/`highAerobicAU`/`anaerobicProxyAU`/`unclassifiedAU`、
    `unknownWorkouts`、`classifiedCoverage`、`classificationMethod`）；
    `physiologicalRecovery.value` 增加 `components`/`missingComponents`/`baselineNights`/`trendNights`，
    `trainingReadiness.value` 增加 `range`/`physiologicalCap`/`sessionCap`/`weeklyCap`；
    envelope 增加 `mode`（数值性质，如 `complete`/`estimated`/`workout_only`/`pending`，随指标而异）、
    `evidenceAt`、`validBefore`。`complete_response` 要求八项指标均 available
  - `/athlete/history?metric=trainingLoad` 的点以急性负荷为 `value`，`components` 携带 `chronic`、`balance`、`dailyLoad`；
    另支持 `metric=sessionRecovery`/`loadFocus`/`runningFitness`（`value` 为长期总分，`components`
    含 `referenceDailyScore`、`a70MPS`、`vTMPS`、`v6MPS`、`v90sMPS`、`bL`、`rangeLow`、`rangeHigh`）；
    `metric=runningAbility`/`abilityEstimate` 在任何栈上都返回 `409 model_version_unsupported`
  - 运动模型的激活、产物缺失与读取故障分别表达，见下方状态表
  - `/detail` 可选 `modelQualification.trainingLoad`（`status` 与 `reasonCodes`）：`eligible`（完整心率）/ `conditional`（估算）/
    `ineligible`（未知）/ `pending`（尚未算出）。旧的 `runningAbility` 资格字段已退出
  - schema4 栈的 `/detail` 可选 `runFitness`：`single`（单次跑力：`status`、`evidenceTypes`、`hrNormalized` 的 `a70MPS`/`score`/
    `scoreSensitivityRange`/`abilitySensitivityRange`/`netSupportedSeconds`/`gradeMode`/`segments`，确认比赛的 `raceEquivalent`，
    `retention`、`hrMaxSuggestion`、`reasonCodes`），`referenceDailyScore` / `referenceDate`（训练日前一天长期状态按同一固定政策的分数）
    与 `deltaToReference`。来自该训练本地日的已发布日状态；当天尚未（重新）发布时省略。冷启动无基准时不给差值
  - 含训练效果组件的栈（`rai-v2-69efefa730b47818` 起）的 `/detail` 可选 `trainingEffect`（`rai.training_effect/1`）：
    `aerobic` / `anaerobic` 各为 `{value, label, status, reasonCodes}`，`value` 0.0–5.0（一位小数）或 `null`（不可用，`label` 为空、
    `status=unavailable`，绝不以 0 冒充），`label` ∈ `none|minor|maintaining|improving|highly_improving|overreaching`，
    `status` ∈ `complete|estimated|unavailable`；另含 `epocPeak`（ml/kg 当量代理值）、`epocPeakAtUs`、`trainingLevel`、
    `trainingLevelStatus`（`observed|estimated|default`）、`anaerobicWorkM`、`anaerobicReserveM`、`anaerobicPeakM`、
    `highIntensitySeconds`、`unsupportedSeconds`、`bouts`、`policy`、`inputHash`。常见原因码：`hr_reference_missing`、
    `hr_exposure_insufficient`、`speed_reference_unavailable`、`effort_features_missing`、`short_sprint_uncorroborated`、
    `bout_uncorroborated`、`indoor_speed`、`ability_reference_exceeded`、`training_level_estimated|default`。
    旧栈、未分析或栈尚未算到这次跑步时省略。RAI 自有模型，不是手表厂商的训练效果
  - `/detail` 另含可选 `loadFocus`：这次课次的 `knownAU`、四桶 `buckets`、区间秒数 `seconds`、
    跨午夜按日切分 `days`、`classificationMethod` 与 `reasonCodes`；旧栈或栈尚未算到这次跑步时省略，
    负荷未知时 `knownAU=null`（原因 `load_unknown`），不把未知当低强度
- 首页：`GET /v2/product/overview`

### 跑力（schema4 栈，`rai.running_fitness/1`）

所有数值由服务端计算；iOS 不再本地推算配速区间或成绩。active 不是 schema4 栈时这些接口返回 `409 model_version_unsupported`，
未启用返回 `409 not_product_activated`。

- `GET /v2/analysis/running-fitness/current` — `{schemaVersion, assignment, runningFitness}`，`runningFitness` 与 `/athlete?schemaVersion=rai.athlete_model/4`
  中的同名指标相同：`overall`（`score`/`rawScore`/`range`/`basis`/`marathonEquivalentSeconds`）、`referenceDailyScore`、
  `params`（`a70MPS`/`vTMPS`/`v6MPS`/`v90sMPS`/`bL`/`bS` 及识别状态）、`dimensions`（`endurance`/`threshold`/`speed`/`sprint`，
  各含 `status`、物理锚点、`rating`、对应区间 `zone`、`evidenceHint`）、`predictions`（5k/10k/half/marathon 的 `seconds`、`range`、
  `predictionSupport`、`targetEligible`、`longRunCovered`、`conditions`）、`zones`（Z1–Z6 的快/慢配速、`support`、`schedulable`、
  `reasonCodes`）、`racePaces`、`preparation`、`support`、`stability`、`singleRuns`（近 42 天单次点）与 `reasonCodes`。
  范围为确定性角点“模型范围”，不是概率
  - iOS 跑力详情用半圆刻度展示总分，并将四项能力按 `dimension.zone` 对应到 Z2/Z4/Z5/Z6 的训练配速区间；
    不把 `speedRange` 的模型不确定范围当训练区间，不在客户端补算缺失边界或评分。冲突、缺失区间显示待补充，
    默认假设区间明确标为仅参考。基础指标独立读取当前可展示的外部 VO₂（优先）或 RAI VO₂（标实验性），
    乳酸阈值配速来自 `dimensions.threshold.paceSecondsPerKm`（估计须注明）；乳酸阈心率来自 `lactateThreshold.heartRate`，
    `bpm` 为 null 时显示 `--` 与缺少的证据，不用最大心率比例冒充该指标
  - schema4 的 `runningFitness.value.lactateThreshold`（可选，`rai.lactate_threshold/1`，与跑力同 generation；schema2/3 不含）：
    `definition`（`rai_t40_working_proxy`）、`status`（collecting / prior_based_proxy / estimated_proxy / field_calibrated_proxy / conflict）、
    `updateStatus`（confirmed / pending_confirmation / none）、`pace`（`speedMPS`、`paceSecondsPerKm`、`basis`、`freshness`、
    `speedModelRange`、`trainingSpeedRange`、`definitionSensitivitySeconds`=[2400,3600]、`speed60MPS`）、`heartRate`（`bpm` 可为 null、
    `basis` collecting / preliminary / supported / conflict、`method`、`definition`（`rai_t40_working_proxy` 或 `field_tt30_last20`）、
    `freshness`、`modelRange`、`rangePartiallyIdentified`、`independentDays`、`effectiveDays`、`supportSeconds`、`evidenceDay`、
    `observedHRR`、`looMaxDeltaBPM`、`reasonCodes`）、`trainingUse`（`heartRateEligible` 恒为 false）、`evidence`（按日证据）与 `reasonCodes`。
    范围是模型范围，不是置信区间；没有单独的乳酸阈值读取、历史或证据接口
- `GET /v2/analysis/running-fitness/history?from=&to=&view=&cursor=&limit=` — 逐日 `days`（长期总分、同政策日常基准、参数、
  当日单次点、`publicationID`）。`view=revised`（缺省，当前算法与输入下的历史，可含后来补传、事件在评估日前的训练）；
  `view=published`（每天在当天结束前最后一次发布的不可变结果，即使后来被重算替换）；`view=as_known` 返回
  `409 historical_input_unavailable`。范围最长 366 天，缺失日不插值；游标绑定数据集、栈、视图与范围
- `GET /v2/analysis/running-fitness/evidence?date=&dimension=` — 某个已发布日状态的证据清单（训练、日期、类型、维度、权重、物理量）

### 跑步能力测试（只读，`rai.tt30/1` 30 分钟计时跑、`rai.speed6/1` 6 分钟速度测试）

确认测试仍写 `POST /v2/model-inputs/workout-efforts`（`maximal_time_trial` + `rai.tt30/1` 主段）；以下三个接口只读、不写库。
`protocol` 缺省 `rai.tt30/1`，可为 `rai.speed6/1`（确认写 `speed_test` + `rai.speed6/1` 主段，330–390 秒），其他值 `422 invalid_test_protocol`；多余参数 `422 invalid_field_test_query`；激活与发布错误同跑力接口。

- `GET /v2/analysis/running-fitness/test-guide?protocol=[&recentDistanceM=&recentSeconds=]` — `rai.field_test_guide/1`：
  `checks`（`readiness_low`、`high_intensity_recovery_pending`、`hr_reference_missing`、`hr_reference_estimated`、`recent_test`，均为建议不阻断）、`pacing`（`basis`
  state／recent_performance／perceived_effort_only、`startSpeedMPS`=vT（速度测试为 v6）、`targetSpeedMPS`=能力曲线主段时长的速度、`targetSpeedRange`（目标 ±2% 配速带）、`reasonCodes`）、
  `due`（never／not_due／due ≥56 天／overdue ≥84 天）、`lastTestDay`、`daysSinceLast`、`watchWorkout`（热身 900 秒、主段 1800 秒或 360 秒、放松 600 秒；
  有配速范围时主段带平均速度提醒，30 分钟测试的提醒带覆盖建议起跑速度）。近期成绩两个参数须同时给出（3 km–全马、150–900 秒/公里，否则 `422 invalid_recent_performance`），
  只用于本次配速建议，不存储、不进入模型
- `GET /v2/analysis/running-fitness/tests?limit=`（1–50，缺省 20）— `rai.field_tests/1`：已确认的 30 分钟计时跑与 6 分钟速度测试，按开跑时间从新到旧；
  `segment`（按当前特征评估确认的实际主段时长；同输入的阈值产物提示心率未稳定时附 `hr_not_settled` 建议）、`status`（按完跑日发布判定 counted／limited／not_counted）、`updating`
  （完跑日等待发布，此时不给 `after`）、`before`／`after`（开跑前一日／完跑日的干净发布：阈值速度与配速、阈值维度状态、
  阈值配速依据与阈值心率及方法、`thresholdHeartRateBasis`（仅当乳酸阈值与该日跑力输入一致；conflict 时不是可用阈值心率）、速度维度 `speedMPS`／`speedPaceSecondsPerKm`／`speedStatus`、5K／10K 预测、Z4、Z5；开跑前一日没有干净发布时按该日结束时回放，`replayed=true` 且无阈值心率）
- `GET /v2/workouts/{id}/test-suggestion?protocol=[&startOffsetSeconds=]` — `rai.field_test_suggestion/1`。提供 `startOffsetSeconds` 时评估指定的整秒起点；非法值 `422 invalid_start_offset`。
  返回 `fits`、`segment`（起点、时长、覆盖、主段均速与距离、前后半程速度比、`expectedStatus`、`checks`）。
  30 分钟测试识别到活动分段时带 `recordedMain=true`；提前结束时返回实际主段时长、`fits=false` 和 `test_main_incomplete`。
  无可识别分段、且未指定起点时返回 `test_main_confirmation_required`，由用户选择实际起点。6 分钟测试仍以最快 360 秒窗口建议起点。无特征时 `409 features_not_ready`。
- `POST /v2/analysis/running-fitness/reanalyses` — 头 `Idempotency-Key`（1–128 字符）必填；正文
  `{"workoutIDs":[…≤100]}` 或 `{"from":"YYYY-MM-DD","to":"YYYY-MM-DD"}`，另需 `"view":"revised"`、`"referencePolicy":"current_effective"`、
  `"algorithmVersion":"v1"`（只能指定 active 栈的算法，不能选任意代码）。同键同请求返回同一操作，同键不同请求 `409 idempotency_conflict`，
  其他非法请求 `422 invalid_reanalysis_request`。成功返回 `202`，只表示已排队：受影响范围为起点到终点 +89 天（不超过今天），
  只重排其中已经发布过的日发布，最早一年内
- `GET /v2/analysis/running-fitness/reanalyses/{operationID}` — `status`（`queued`/`running`/`completed`/`failed`）、
  `totalDays`/`completedDays`/`failedDays`。状态由各日发布的代数推导；失败保留原发布，不置零、不伪报完成
- 任务：`GET /v2/jobs/{id}`

### 运动模型状态

`GET /v2/analysis/athlete` 的 HTTP 成功表示已返回模型快照，不能据此认定每项指标都有可展示数值。
各项以 `envelope.modelStatus`、`productReasonCodes`、`state`、`freshness` 和 `technicalError` 表达实际状态。
`productReasonCodes` 保持冻结的字典序；`primaryReason`（可省略）按明确优先级给出应展示的那一个：
未启用/版本/读取故障 → 待计算 → 来源 → 同步未完成 → 历史不足 → 具体输入（心率、负荷、恢复）→ 数据已过期 → 证据不足。
iOS 优先显示 `primaryReason`，旧服务端没有该字段时取 `productReasonCodes` 第一个。
状态 `collecting`、`collecting_baseline` 优先于过期。跑力 v1 不再要求长跑：一次带心率、5 分钟以上且有 ≥180 秒合格稳定片段的跑步
即可产生单次跑力与初步长期估计；没有任何证据时为 `collecting`，App 提示完成一次稳定跑步即可开始估计。

| 条件 | HTTP / 模型状态 | 产品原因码或错误码 | iOS 文案 |
|---|---|---|---|
| 无 active assignment 或 active 为 legacy | 409 | `not_product_activated` | 尚未启用 |
| 当前栈当天无可读发布，且没有该代数的终止失败任务 | 200 / `pending` | `model_result_pending` | 正在计算 |
| 当天已有干净发布，之后的同步使其正在重算 | 200 / 上一次发布各指标的实际状态，顶层 `updating=true`，`notices` 含 `model_result_updating` | — | 今日模型更新中（显示上一次结果） |
| 当前栈无可读发布且该代数任务已失败，或某项产物校验失败 | 200 / `technical_failure` | `technical_failure` | 读取失败，下拉重试 |
| active 为上一版栈（自动激活完成前或回滚后）且当天无可读结果 | 200 / `model_switching` | `model_switching` | 服务器正在更新模型，稍后自动恢复 |
| 激活栈不在发布注册表（只保留当前与上一版） | 200 / `unsupported` | `unsupported` | 服务器正在更新模型，稍后自动恢复 |
| 旧 App 的 schema 表达不了该指标（如 schema2 遇到估计分数），或 App 不认识的模型版本／顶层 schema | 200 / `model_update_required`（后两者由 App 判定） | `model_update_required` | 有新功能，请更新 App |
| 计算结果证据不足或已过期 | 200 / 对应模型实际状态 | `insufficient_evidence` / `data_stale` 等 | 数据还不够 / 近期没有新数据 |

前五种情况中，200 响应的缺失指标 `value=null`；不会用零补齐。全无 `state=available` 的指标时
`responseState=unavailable_response`，部分为 `partial_response`，全部可用才为 `complete_response`。
数据库或 assignment 元数据等读取故障可返回 `503 athlete_model_unavailable`，不等同于未激活。

`envelope.mode` 与技术状态正交：`estimated` 表示输入缺失下的有限估计（恢复总分≤75、置信度≤0.40；
准备度区间宽度≤10 才给点估计并取保守端），`workout_only` 表示仅有训练负担信息（准备度 `score=null`，疲劳/负荷仍可独立展示）。
计算成功的产物可以因证据不足没有数值；读失败不能叫 estimated。模型级新原因码（`night_data_missing`、`night_sparse`、
`recent_trend_used`、`estimate_expired`、`regularity_collecting`、`session_intensity_unknown`、`submax_prior_used`、
`ability_source_disagreement`、`load_baseline_insufficient`、`short_repetition_unsupported` 等）保留在 `reasonCodes` 供审计；
恢复 v4（`rai.recovery.physiological/4`）沿用恢复组件结构，新增可选 `inputBasis`、`meanSamples`、
`baselineCenter`、`baselineScale`。`inputBasis` 为 `recent_mean`（最近最多 7 个有效夜／日的算术均值）、`observed`
（当晚睡眠）、`user_entered`（静息心率）或 `default_baseline`（HRV 50 ms／RHR 60 bpm／睡眠 8h）。历史查询有界为
180 天；`observed=null` 保留当晚缺测语义，`used` 才是实际计算值。缺测可返回 `available` + `mode=estimated`，
取消估计模式的 75 分封顶及每缺失组件扣 5 分，分数使用同一 0–100 公式，估计状态与置信度独立表达证据质量。
健康数据缺失不再要求最近 7 天或 48h 内有证据；日界到期仍返回 expired。训练准备度模型保持 v4，当前 v4.1 policy
也取消估计模式 75 分封顶，继续遵守训练负荷与课次疲劳可用性要求。新 configHash/stack 区分策略修订。

`productReasonCodes` 经 `MapReasons` 映射到冻结字典（恢复相关新码 → `recovery_data_incomplete`、
`ability_source_disagreement` → `source_conflict`、`load_baseline_insufficient` → `not_enough_history`、插补负荷的 `load_imputed` / `recent_load_imputed` → `missing_heart_rate` 等），iOS 用既有文案本地化。

历史接口绑定 active assignment：注册表内的栈按该发布配置校验，其他版本返回 `409 model_version_unsupported`；
`view=as_known` 返回 `409 historical_input_unavailable`，不能由当前发布指针重建过去的已知视图。
历史分页游标绑定数据集、指标、栈和 assignment version 等上下文，切换后旧游标返回 `409 history_cursor_mismatch`。

iOS 将响应解码失败或未知顶层 schema 记录为本地 `athlete_response_invalid`，保留上次成功结果并显示刷新失败及结果时间；
首次加载尚无成功结果时显示未就绪或读取失败。只有明确收到 `not_product_activated` 才按未启用处理并清除缓存模型。

## 训练
- 读取：`GET /v2/training/plans/current`、`/plans/{id}`、`/effective[/{version}[/audit|/detail]]`、`/history[/versions]`、`/executions/{id}`
- 写入：`POST /v2/training/plans`、`/plans/{id}/changes`、`/plans/{id}/overrides`、`/executions`、`/executions/{id}/changes`
  - 自适应训练覆盖在目标比赛日引入已安排的手动 TEMPO／INTERVAL 冲突时，返回 422 `training_quality_on_goal_day`。
- 训练输入适配器：schema4 栈用 `schema4-v1`（消费 v4 complete 与 estimated 准备度，阈值固定 60；estimated 只走保守下调，
  不自动增加强度或里程；workout_only 不推断恢复正常；另消费跑力的可排课区间配速）。没有可读的 schema4 栈时用 `legacy-v1`
  （无模型信号）；已生成的计划保留生成时的适配器（含旧的 `schema2-v2`／`schema3-v1`）以便回放。
  生成器 `training_plan/v3`：轻松跑→Z2、长跑→Z2、恢复跑→Z1、节奏跑→Z4、间歇→Z5，取区间中点配速；区间不可排课时该课只给心率目标并在
  `reasons` 记 `pace_zone_unavailable_hr_only`，不回退到其他区间或旧公式。旧栈不再提供配速目标。负荷焦点在 v3 中只作事实描述
  - 启用 `training-pace/1` 的栈（`workout_pace_review` v2）上新生成的 v4 计划不再取六区中点，冻结上下文写入 `paceTargetPolicy`、
    `paceTargetPolicyHash` 与 `paceTargetSource`（跑力实际发布日、run ID、generation、栈、manifest、计划评价日、状态、新鲜度与原因），
    即使零条配速信号也写入。来源是生成日及以前 42 个本地日内同栈最近一次干净发布，在生成日按日历重评新鲜度与直接证据窗口；
    最近干净发布为冲突、缺证或过期时采用该结论，不再向前搜索。按课型给 `paceSPerKM`：恢复课不给配速（`pace_target_effort_based`）；
    轻松／跨步取 `min(A, 0.84·vT)`，长跑与专项长跑的轻松段取 `min(A, 0.82·vT)`（低于 `0.76·vT` 不给）；节奏 `0.91·vT`、阈值 `0.98·vT`
    （需 `established` 且阈值维度 supported）；间歇按主组 180／240 秒取 `min(v(600|720), 1.12·vT)`，需直接 `v6` 证据且严格大于
    `1.03·vT`，不给数字心率；比赛配速课沿用比赛评估。依据不足记 `pace_target_unavailable`，按 `targetHR`（若有）或体感执行。
    无 `paceTargetPolicy` 的旧冻结上下文按原中点语义回放；未知非空策略停用自动配速。
- 自适应计划：`POST /v2/training/plans` 的 `config` 带 `"version":"training_config/v2"` 时必填 `startDate`（本周周一）、
  `availableDays`（2–7 天）、`longRunDay`；`goal`（`type/date/distanceM`，可选 `targetTimeS`）与 `baselineWeeklyS` 可选，不接受
  `weeks`、`baselineWeeklyM`、`previousLongM`。由 `training_plan/v4` + `coach_parameters/v3` 生成。
  迁移 61 追加 8 个完整周中活跃周的时长中位数参数，历史读取窗口为 63 天；迁移 60 的 `coach_parameters/v2` 与既有发布
  保留用于回放，不自动迁移旧 v3 计划。`/changes` 的 `update_config`
  可设置／更换／清除目标，版本与 `startDate` 不可改，新设或更改的比赛日须在今天到今天后 2 年之间（建计划时同样；上限按今天而非 `startDate`，
  否则 `422 invalid_training_config`）。比赛课 `durationS` 最长 24 小时（随目标成绩），其他课次最长 6 小时。
  覆盖日期须在当前窗口内（`422 training_date_out_of_range`），v4 计划的覆盖会排队重算：回执是把这次改动合并进上一版的有效版本，
  剩余周的重排要等重算发布，客户端随后读取 `/v2/training/plans/current`（届时 `generationState` 为 `queued`／`running`）。
- v4 有效版本新增：`asOf`、`windowStart`、`mode`（`race`／`fitness`）、`weeks[]`（`index/startDate/detail(past|current|next|outline)/
  phase/state/levelS/budgetS/plannedS/targetS/actualS/hardFocus/reasonCodes` 等）、`goalStatus`（`category/phase/daysToRace/prepStartDate/
  targetTimeS/predictedTimeS/gapRatio/assessment/racePaceSPerKM/completed/reasonCodes`）；课次新增 `focus`、`purpose`、
  `changedFrom`（`date/type/focus/durationS/reasonCode`）、`outcome`（用户添加或改期的课在有效版本上带当天的 `outcome`，其下的生成休息槽——
  `user_key_session_day`（强度课）或 `user_session_day`（其他课型，`training_plan/v4.6` 起）——不再标 `extra`）。生成的跑步课 `durationS ≥ 1800`，`distanceM` 为按区间配速的估计；
  轻松跑与长距离也可带 `steps`。字段均为增量，v3 计划的响应不变
- 周摘要口径（`training_plan/v4.6`）：本周按计划执行时 `plannedS` 为本周课表（含手动课）时长之和；本周偏离计划进入重排后为
  “已过去日子的计入量（按天：完成且与计划相差不超过 10 分钟的课按计划量、不足半节轻松跑的计划外短跑不计，其余按实跑；这些差额全周合计超过 10 分钟时全部按实跑）+ 今天起的有效课时”，已被重排吸收的漏跑课不重复计入，
  主动跳过／取消的课不计入。`targetS` 为本周决策所排的量（不含用户课的周模板，从计划开始日起算；已安排的手动课合计更多时取手动课），仅高于 `plannedS` 时出现：跳过、取消或未补的课不会压低它，用户删除自己的手动课会；下周决策的完成率分母取
  `max(targetS, plannedS)`。新增原因码：`daily_schedule_rebalanced`（因漏跑、欠量、提前跑或用户改动重排剩余训练日，课次 `changedFrom` 与周 `reasonCodes`）、
  `user_session_day`、`user_session_budget`（为手动轻松／长距离／恢复课让出预算）、`user_session_exceeds_budget`（手动课超出周预算，计划级建议）。
  长距离日当天准备度低或极低时，长距离当天就顺延到本周之后的已选训练日（`changedFrom.reasonCode=daily_readiness_reschedule`），次日看到的与当天一致；
  没有可顺延的日子则本周不再安排。周内重排中若长距离日因前日计划外跑步、固定课占位或相邻关键课间隔限制无法安排在原日，则回退到本周其他满足间隔与剩余预算的已选训练日（优先离原长距离日更近的日子）。同周另一节强度课因被挤掉排不下时给出计划级建议 `quality_session_not_placed`。
  `outcome: missed` 仍照常返回（手表课表据此排除），App 不再展示“未完成”标签
- 手表结构（OpenAPI 1.30.0）：当前计划类响应（建计划、`plans/current`、`plans/{id}`、`changes`、`overrides`、`effective`）里，
  `status=scheduled`、非休息、`outcome` 不是 `done`／`missed`、日期不早于 `asOf`（v3 计划无 `asOf`，全部可排课次）的课次带可选
  `watchWorkout`（`planID/displayName/activity/location/warmup/blocks/cooldown/completion`）。分段按 `steps` 展开：首个 `warmup` 与末个
  `cooldown` 为热身／放松，`work` 为单段，`repeat` 为 `重复 × [快段, 慢跑恢复]`；无步骤时为单段（比赛优先距离，其余优先时长）。
  每步至多一个提醒，配速（`speedRange`，m/s，`average`）优先，缺失时回退 `heartRateRange`（bpm）：恢复跑默认只给心率，用户修改过且带配速时按轻松跑配速带；轻松／长距离
  配速带 `[0.97, 1.08]×配速`；节奏 ±3%、间歇快段 ±2.5%、比赛 ±3%（不回退心率）；加速跑的快段、热身、恢复与放松不挂提醒（轻松段除外）；加速跑与专项长跑改时长后步骤被清空，标题与步骤名回退为课型名；
  专项长跑中段按 `goalStatus.racePaceSPerKM` ±3%；手动课按自填配速 ±3% 或心率，能力测试课不挂提醒。`completion.minRunS|minRunM`
  为计划 `DoneRatio`（0.5）乘时长或距离，手动新增课省略。`planID` 为 `(计划, 课次, 日期, 结构)` 的确定性 UUID。该字段只在响应时派生，
  不入库、不改变版本哈希；`/effective/{version}`、`/audit`、`/detail`、`/history` 不带。

本机独立 Debug 验收的 `training` 入口调用上述相同训练接口，`daily` 调用既有 daily-facts/VO2 同步接口；
不增加 API 路径。工具报告只导出状态和计数，日常同步轮次结束不构成所有流回溯完成的证明。

## 心率参考 v3 契约

现有 `/2` 输入请求与读取契约保持不变。
解析、时间语义、默认模式和验收规则见
[心率参考 v3](ARCHITECTURE.md#心率参考-v3)。

- 继续使用 `POST /v2/model-inputs/hr-references`。model-input 请求增加可选 `schemaVersion`，
  缺省维持既有 `/2`；明确选择 `rai.hr_reference/3` 才接受新 payload。支持版本通过握手能力
  `hrReferenceInputSchemas` 公告；服务端不支持时客户端禁止静默丢字段回退。
- `/3` 的 `payload.maxHR` 为独立对象，包含 `value`、`basis=measured|user_setting`、`method`、可选
  `measuredAt`、`unit=bpm`；`basis=measured` 时必须有测量日期。静息对象用 `payload.restingHR`，
  包含 `mode=automatic|manual` 和可选 `manualValue`（与最大心率值对象使用相同的日期／依据字段）。
  `automatic` 下 `manualValue` 是备用值，`manual` 下是固定值且必填。
- 外层 `effectiveFrom`／`effectiveThrough` 与测量日期独立；`recordedAt` 由服务器生成。
  `/3` 输入按独立组件的明确变更应用：至少提交一个组件；未提交的组件保持原设置；静息模式明确提交，
  清除备用值须显式 `manualValue:null`（仅自动模式允许），不能把字段缺席解释为清除。
  按目标生效时刻解析后的组合仍须满足最大心率高于静息设置；已保存测量时间不得因修改另一组件刷新。
  原样规范化并保存不可变变更，不将“当前设置”复制进省略字段；内容哈希和重试身份只依赖这次变更。
  `/3` 不接受 `supersedesId`；使用不可变组件变更及独立撤销接口。
  解析时分别按组件有效日期、服务端提交顺序确定选中事件，显式清除必须遮蔽更早备用值，不能复活旧值；
  回溯更新、撤销及晚到变更均按同一规则重放并保留血缘，不按客户端时钟决定提交顺序。
- `GET /v2/analysis/parameters` 保留旧 `hrReference`（已保存的旧格式输入视图，非计算采用证明），
  新增 `savedHRSettings`（独立组件的保存值／模式／有效期）和 `resolvedHRReference`（当前目标时刻
  在 active 新模型下实际采用的参考，由只读一致性快照运行同一纯解析器；active 为旧栈时为空，不宣称旧栈已采用新规则）。`GET /v2/workouts/{id}/detail` 新增 `heartRateReference`，
  读取这次训练已发布产物中的解析证据；未算到时为空并携带待算状态，不能拿当前参考填充。
- 2026-11-15 已部署（镜像 `054fabd`）：`/parameters.observedRestingHR` 返回稳定静息心率建议，或 `null`；包含
  `value`、`sampleDays`、`latestSampleAt`、`policyVersion=rai.hr_suggestions/1`。它独立于保存值和 active 栈的
  解析证据，不写设置、不排分析任务。读取只使用已完成、未删除、非手填的 HealthKit 静息心率样本，按稳定来源
  分组，每个本地日最多一个；28 天内至少 14 天、近 7 天至少 3 天、最近观测不超过 3 天，至少 80% 的日值
  距中位数不超过 5 bpm，近 7 天中位数与整体相差不超过 3 bpm；取整体中位数并四舍五入。
  这些是待校准的产品推荐门槛，不改变模型基线规则。App 仅在静息为固定值（`manual`）且与填写值相差至少 3 bpm 时提示，
  并优先推荐改回自动；自动模式下不提示，只显示 `resolvedHRReference.restingHR` 的实际来源。
- `/parameters.observedMaxHR`（OpenAPI 1.31.0 起为 `MaxHRSuggestion`）：近 365 天跑步中持续 15 秒以上的最高心率
  （`peakHR15`，缺失时退回连续 30 秒中位数），与详情页 `hrMaxSuggestion` 同口径；读取当前特征合同、当前事实代数的
  `workout_feature_cache`，未命中时只读 active 栈同代数的结果，不读其他栈（无 active 栈时只读特征缓存）；取整后不在 30–219 bpm 的峰值直接跳过，
  不遮挡其他训练。包含 `value`（取整 bpm）、`date`（数据集
  本地日）、`observedAt`（运动开始时间，UTC）、`workoutID`、`policyVersion=rai.hr_suggestions/1`，或为 `null`。
  与 `savedHRSettings`、`observedRestingHR` 来自同一只读快照，不写设置、不排任务。
- App 心率表单仅填写最大／静息心率，不再展示年龄、测量日期、依据、模式或适用日期控件。
  手填新值按 `basis=user_setting` 保存，不捏造 `measuredAt`；采用最大心率建议且保存时数值未改时，按
  `basis=measured`、`method=wearable_estimate`、`measuredAt=observedAt` 保存。外层 `effectiveFrom` 取握手
  `timezone`（数据集时区）的保存当天零点。当前生效的是旧 `/2` 设置时，App 允许原值确认保存为不带日期的 `/3` 设置。
  静息值填写后使用 `manual`；清空并保存显式切回 `automatic`、`manualValue:null`。
  未改数值保留原证据；推荐只填入草稿，经保存确认才提交。最大心率建议仅提示高于当前填写值的数值。
- 解析对象包含 `schemaVersion`、`policyVersion`、`stackID`、`targetAtUs`、`evaluatedAtUs`、
  `inputHash`；`maxHR`／`restingHR` 各自包含 `value`（可空）、`source`、`basis`、`status`、
  `referenceID`（若有）、`effectiveFrom`、`measuredAt`（可空）、`recordedAt`、`ageDays`（日期未知时空）、
  `sampleDays`／`latestSampleAt`（自动参考）、`reviewRecommended`、`reasonCodes`。
  来源区分 `manual`／`manual_fallback`／`baseline_28d`／`baseline_sparse`／`unavailable`，
  状态区分 `complete`／`estimated`／`unavailable`；不能用“已保存”状态替代解析状态。
- 新增精确原因码：`rhr_manual_review_due`、`rhr_measurement_date_unknown`、`rhr_sparse_baseline`、
  `rhr_manual_fallback`、`rhr_observations_insufficient`、`legacy_date_semantics`、`historical_assumption`、
  `hrmax_first_reference_backfilled`（跑步早于第一条最大心率设置，用该设置评估，状态 `estimated`）。
  最大心率缺失和真实参考冲突仍独立返回。原因码是状态解释，不产生 0 分或默认健康值。
- 状态判定（新栈 `rai-v2-686b3533f9072976` 起，策略串仍为 `rai.hr_reference.policy/3`，以 `stackID` 区分）：
  最大心率 `user_setting` 在训练晚于服务端记录时间时为 `complete`（日期未知不再降级，也不再误报 `rhr_` 原因码）；
  训练早于记录时间，或任一组件的实测时刻晚于训练时，为 `estimated` + `historical_assumption`（实测晚于训练的值
  仍参与计算、不再丢弃，证据保留真实 `measuredAt`）；`age_estimated`、首条回填、旧 `/2` 设置仍为 `estimated`。
  静息心率规则不变：固定值（`user_setting`）、稀疏基线、备用值、超过 90 天均为 `estimated`，标准 28 天基线为 `complete`。
- `trainingLoad`／`trainingEffect` 继续遵守缺失为 `null` 的规则，新增参考质量与原因的传递，
  不覆盖采样质量；有氧与无氧独立返回状态。旧栈中缺少解析对象不得由 App 猜测原因。
  `/parameters` 和 `/detail` 都是读取路径，不因读取创建分析任务或改写输入。

## 配速区间 v3 契约

`GET /v2/workouts/{id}/pace-analysis` 返回 `{workoutID, paceAnalysis}`（OpenAPI 1.17.0 起从 `/detail` 移出，`/detail` 不再携带该字段）。服务端优先返回日发布预计算的结果（模型栈组件 `workout_pace_review`，产物 `workout_pace_reviews`）；该日正在重算但自上次发布以来的变化都晚于这次跑步结束时仍返回已发布结果，其他情况读取时回放，内容相同；App 先渲染详情再补齐配速卡片。`paceAnalysis` `schemaVersion=rai.workout_pace_analysis/1`、`policyVersion=pace-zones/3`。旧 `zoneSummary` 的 `pace-zones/2` 及 `distanceDistribution` 保持原义。

- `defaultView`：`personal`（有成功个人分类）、`absolute`（只有实际配速分布可用）、`summary`（没有可用速度分段）。
- `personal` / `absolute` 复用 `WorkoutZoneSummary` 类型，仅消费其中的配速字段；无心率／刺激推断。状态沿用具体原因，另有 `personal_evidence_insufficient` 和 `model_version_unsupported`。不存在后台参考准备任务，缓存未命中直接纯计算，不输出虚假 pending。
- `reference` 无个人边界时为 null；否则含 `source=pre_run|post_run_estimate`、`evidenceCutoffAtUs`、`latestEvidenceAtUs`（可空）、`includesTargetWorkout`、`view=revised`、`freshness`、`inputHash`、确定性 `profileID`、`stackID`、`manifestSHA256`、跑力 `policyHash`、`purpose=workout_review`。时间戳为 UTC epoch 微秒。参考为本次复盘用途，不提供给处方生成器。
- 训练前参考仅含本次开始前已结束的训练；无可用边界时允许本次结束时的估计。普通证据窗口 42 本地日、比赛 90 本地日，沿用现有资格／衰减；训练后的事实不参与。有效性相对目标训练而非今天评估。日发布不是前提。补传及有效设置修订可改变修订结果。
- `absolute.paceZonePolicyVersion=absolute-pace-support/1`；采用与个人区间相同的完整速度支持策略，固定分组 `under_4`、`4_to_5`、`5_to_6`、`6_to_7`、`over_7`，秒/公里边界 `[0,240)`、`[240,300)`、`[300,360)`、`[360,420)`、`[420,+∞)`。服务端可以按慢到快返回；客户端以标识和边界解释，不依赖数组索引。
- 两个结果均返回逐段时间、积分距离、占比和覆盖；占比分母为各自成功分类时长，覆盖分母为有效活动时间。受限插值、暂停、来源冲突和异常策略同现有基础。暂停时长冲突返回 `timing_unavailable`，该状态下旧共用类型中的数值占位不表示测得零，客户端不展示分区或覆盖。无速度时不以平均值补轨迹。
- 数据库错误正常向上传播；受预算限制的分析失败返回 `input_unavailable` 和具体原因。个人计算失败保留独立算出的实际配速分布。GET 不写库或创建任务。

### 五区复盘 `fiveZoneReview`（OpenAPI 1.24.0，可选）

启用 `pace-zones/4` 的栈在 `paceAnalysis` 内增加 `fiveZoneReview {policyVersion, summary, reference}`，旧字段不变；未启用的栈不返回该字段。
五区为恢复、轻松、稳态、阈值、超阈，以跑力 40 分钟速度 `vT` 的 0.76／0.88／0.95／1.03 在速度域切分，左闭右开（等于切点进入较快一档），
Z1 慢端与 Z5 快端为 null。参考按开跑时回放（排除本次及同时结束的训练），无可用参考时按结束时回放（`post_run_estimate`）；
`includesTargetWorkout` 只在本次实际贡献阈值证据时为真。参考依据：阈值 supported（有待确认变化或 stale 时标估计）、`hrr_prior` 估计、
或 `race_only` 下比赛支持的阈值（估计）；否则 `personal_evidence_insufficient`、`zone_anchor_conflict`（曲线冲突）或 `profile_expired`。
两个截点都失败时主状态按冲突、过期、缺依据择一，原因码前缀 `pre_run:`／`post_run:`。有参考且有分类时长时五行全返回；有参考但无速度时
保留五条边界、`paceExposure=[]`；无参考时 `reference=null`。日发布产物 `rai.workout_pace_reviews/2`（迁移 72）在内容哈希、manifest、
组件配置哈希与签发栈校验后服务；跨午夜跑步、缺产物时同版读时回放，产物损坏返回 500 `workout_pace_review_invalid`。

`runningFitness.value.paceProfile`（可选）由同一已验跑力发布在评价日派生，字段 `policyVersion`、`status`、`validUntil`、`reasonCodes`、`zones`；
`available` 时恰为五条且统一 `supported` 或 `estimated`，其余状态区间为空。旧 `zones` 继续服务旧 App。

原生 iOS 跑步详情仅展示 `paceAnalysis.personal` 个人配速区间，不展示配速分布，也不提供切换；个人区间不可用时保留具体原因，不自动回退到 `absolute`。本次估计明确标注“根据本次及此前记录估计，仅供本次复盘”。“更多指标”的区间覆盖同样读取个人区间结果，分类不可用时显示“暂不可用”，不把旧 `zoneSummary.paceCoverage` 的零值混入新版复盘。旧服务不含新字段时继续旧个人区间卡片及旧覆盖来源。重复的“数据覆盖”卡片已移除。服务端仍保留 `absolute`、`defaultView` 及旧统计 `distance-zones/v1` 契约。服务端已于 2026-11-15 部署到云端（镜像 `720d588`），仍未真机验收；本次 iOS 展示调整尚未真机验收。

## 限额
读 / 写 / 上传三条车道，设备与数据集各一个进程内令牌桶（设备默认：读 120/分、写 60/分、上传 30/分（突发 2）；可用 `RAI_RATE_BUDGETS` 覆盖，
真机验收后端 `scripts/local/device.py` 把上传放宽到 120/分、突发 12）。设备桶先判、数据集桶后判，两者都允许才同时扣额；
任一拒绝都不扣额，所以单设备超额只返回 `device_rate_exceeded`，不会顺带耗尽数据集余额。超限返回 `429` 与 `Retry-After`（`code` 为 `device_rate_exceeded`、`dataset_rate_exceeded`、上传并发与积压类 `*_upload_capacity_exceeded`／`upload_capacity_exceeded`／`workout_ingest_backlog_exceeded`，或批量状态读取的 `status_rate_exceeded`／`status_capacity_exceeded`）。
握手 `limits.requests` 返回生效预算，iOS 按其中的上传预算节流日常健康与 VO2 上传。Workout UUID ingest 沿用
独立并发槽与积压额度，不套用日常健康的每分钟预算；遇到 429 按 `Retry-After` 重试。
数据库繁忙返回 `503` 与 `Retry-After`：语句超时 `database_statement_timeout_or_cancel`、事务超时 `database_transaction_timeout`、
锁等待超时 `database_lock_timeout`（如 Workout 整包导入正持有数据集行锁，OpenAPI 1.32.0 起），其他存储故障 `temporarily_unavailable`；日常健康与 VO₂ 上传/覆盖度、模型输入、跑力及运动模型/诊断/历史接口同样透传这些超时/锁类错误码（不再折叠为 `500 internal_error` 或各自的 `*_unavailable`）；客户端均按暂时性错误重试。
同步握手在进程内缓存 60 秒，键包含服务 URL、令牌摘要、collector epoch 和会话 ID，并合并并发请求；失败不缓存，
401/403/409 使缓存失效。每次使用仍检查本地会话为 active；连接、激活与恢复校验始终实时握手。
