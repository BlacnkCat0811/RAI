# RAI 五区配速复盘与课表目标实施方案

2026-11-19 · 审查修订稿（待实施）

## 1. 产品决策

个人配速复盘采用 **恢复、轻松、稳态、阈值、超阈** 五区，以跑力曲线的 40 分钟速度 `vT = v(2400)` 作为个人工作阈值。课表按恢复、轻松／长跑、节奏、阈值、间歇和比赛配速分别给目标。短重复跑与 VO₂max 间歇在配速复盘里共用 Z5，冲刺能力仍在跑力四维中用 `v90s` 和相应证据说明。

现有六区把 `A·(r/0.70)^Beta` 外推到 `r=0.40/0.55`，排课又取两个配速端点的中点。五区解决复盘边界，课型规则解决目标配速。复盘与排课各用自己的版本和依据，开放区间也能用于描述实际跑步。 [当前分区](/Users/ta/RAI/apps/server/internal/runfitness/zones.go:154) · [排课取值](/Users/ta/RAI/apps/server/internal/storage/postgres/training_input.go:436)

高驰 EvoLab 使用六个阈值配速区。部分设备上的佳明 Run Coach 自动模式按课型选择心率或配速。丹尼尔斯区分间歇与短重复跑的训练目的。本方案的百分比和课型目标系数是 RAI 的首版候选值，需要用合成用例验证公式和行为。 [高驰 EvoLab](https://support.coros.com/hc/en-us/articles/10515563934356-EvoLab) · [佳明 Run Coach](https://support.garmin.com/en-US/?faq=IkvWNeIoSd48GIYCjkhlo7) · [丹尼尔斯训练配速](https://vdoto2.com/learn-more/training-definitions)

## 2. 五区分界与证据

先在速度域分类，后转换为 `s/km = 1000 / m/s`。有限区间左闭右开，速度等于切点时进入较快一档。Z1 的慢端、Z5 的快端用 `null` 表达。下表配速按显示精度取整，计算使用未取整的速度。

| 区 | 名称 | 速度相对 `vT` | 阈值配速 4:15/km 时的显示示例 |
| --- | --- | --- | --- |
| Z1 | 恢复 | `< 0.76` | 慢于约 5:36/km |
| Z2 | 轻松 | `[0.76, 0.88)` | 4:50–5:36/km |
| Z3 | 稳态 | `[0.88, 0.95)` | 4:28–4:50/km |
| Z4 | 阈值 | `[0.95, 1.03)` | 4:08–4:28/km |
| Z5 | 超阈 | `≥ 1.03` | 约 4:08/km 或更快 |

心率沿用现有 HRR 分区，五个配速区独立使用实际速度。短间歇、坡道和高温下，两张卡片反映的强度分布可能不同。比赛目标配速仍来自对应距离的比赛评估，马拉松配速可以落在不同个人区间。

### 2.1 参考成功和降级条件

| 跑力证据 | 复盘口径 |
| --- | --- |
| `vT` 有限且为正，日常参考在有效期内，阈值维度 `supported` | 五区可分类。有待确认变化或证据 `stale` 时标记为估计。 |
| `vT` 来自模型估计，依据为 `hrr_prior` | 日常参考在其有效期内时，可展示五区并标记「估计」。`initial` 或 `preliminary` 可走这条路径。 |
| 跑力本身为 `race_only`，有效比赛支持阈值维度 `supported` | 以比赛为依据给出五区，标记为估计，复盘可用。 |
| 阈值缺失或非法，或者阈值证据不足 | 返回 `personal_evidence_insufficient`。 |
| 曲线冲突 | 返回 `zone_anchor_conflict`。 |
| 证据过期，或混合参考退化成 `race_only` | 返回 `profile_expired`。 |

日常／混合参考检查 `DailyValidUntil`，竞赛参考检查 `RaceValidUntil`。应用层按同一数据集本地日期做有效期判断，区分缺依据、过期和冲突。纯策略读取 `State` 已发布的阈值、状态和证据，`v6`、`v90s` 以及旧版 `zone_anchor_conflict` 不参与五区边界。五区共用同一锚点支持等级。策略接收日发布或在截点重建的状态，以及同一时区的评价日。有效期含截止日当天。单个截点依次判断跑力曲线冲突、已知参考是否过期、阈值数值及证据资格。空历史即使带有 `freshness=expired`，也应报缺依据。已知来源的有效期已过才报过期。缺失或不能解析的日期不可视为永久有效。仅允许表中列明的估计依据，未知依据按证据不足处理。

跑后尝试也失败时保留两个截点的原因，可在既有原因列表中注明截点。若两次均无可用参考，主状态按曲线冲突、已知参考过期、缺依据的顺序择一。旧六区自身的边界冲突只影响六区。

### 2.2 单次跑步如何分类

1. 优先在开跑时间回放跑力，目标训练及结束时间等于或晚于开跑时间的活动排除在锚点证据外。若跑前缺有效参考，才尝试以结束时间回放。两个截点都采用 `revised` 视图，补传的既往跑步和事后更正的既往标注可改变复盘。跑后参考的 `source=post_run_estimate` 表示评价时点，`includesTargetWorkout` 单独按本次记录是否实际贡献了五区阈值证据填写。另一场同时结束的活动提供依据、本次被去重或无合格观测时，该值可以为假。iOS 分别显示「含本次记录估计」或「按结束时已有记录估计」，并标明仅供本次复盘。跑前已有有效边界时，速度采样缺失只影响覆盖率。
2. 分区直接消费 `workoutfeatures` 的实际速度支持信号。沿用暂停、停步、重叠来源、离群点与短间隔插值规则。对每段线性速度跨界处切分，分别积分秒数和距离。
3. `fraction = 区间秒数 / 已分类秒数`，`coverage = 已分类秒数 / 可分析活动秒数`。显式暂停从分母扣除。未暂停但停步、缺采样、来源冲突等缺少速度支持的时段计入未分类，有效低速才进入 Z1。活动时间不可确定时返回 `timing_unavailable`。五区距离总和与同一批受支持速度段的积分核对，时间和距离先按未舍入值核对，输出按既有精度舍入。有效参考且有可分类时长时，五行都返回，零时长代表该区未观测到。没有可分类时长时返回状态和原因，前端展示相应提示。
4. 同一版本、同一事实视图下，日发布预计算与详情读时回放应得到相同参考、边界和统计。五区、旧六区与绝对配速共用一次暂停解析及速度信号构建。六区和五区独立选择参考，各自找到可用参考后结束查找，每个实际需要的时间截点最多构建一次完整跑力状态，包含模型既有的逐日留一拟合。旧六区与绝对档保留各自现行的切点等号归属。跨午夜跑按开跑本地日查产物，开跑日发布截点早于完跑时直接走读时回放，跑前和跑后分别使用各自的本地日。 [详情回放](/Users/ta/RAI/apps/server/internal/storage/postgres/pace_analysis.go) · [速度分类](/Users/ta/RAI/apps/server/internal/workoutdetail/pace_support.go)

## 3. 课表按课型给目标

首期适用于启用本策略的自适应 `training_plan/v4`。继续使用现有 `paceSPerKM` 可选单值，`targetHR` 与 `effort` 承载心率或体感。`paceSPerKM` 的标签取决于定稿课型与步骤。节奏、阈值、间歇及比赛专项速度课显示「主段参考」。`strides` 与 `long_race_pace` 显示「轻松段参考」。短加速、组间慢跑和冷身依步骤执行。专项长跑的比赛配速只在中段提示中出现。`A` 表示跑力已有的 70% HRR 等效速度，只参与轻松课配速候选。

| v4 课型 | 配速规则 | 依据不足时 |
| --- | --- | --- |
| `recovery` | 心率参考和体感指导，配速留空。 | 无有效心率参考时，按课表体感和时长。 |
| `aerobic_base`、`strides` | 轻松部分取 `min(A, 0.84·vT)` 作参考。`strides` 的短加速按步骤体感。 | 仅给有效心率目标和体感。 |
| `long_aerobic`、`long_race_pace` | 轻松部分取 `min(A, 0.82·vT)`。`long_race_pace` 的专项主段沿用达标的比赛配速和已有主段提示。 | 轻松部分按心率／体感。缺少合格比赛配速时，保留主段时长及步骤体感，并在主段提示中明确写出。仅有比赛配速时，提示主段数值，轻松段仍可按心率或体感执行。 |
| `tempo` | 主段 `0.91·vT`。 | 按心率／体感。 |
| `threshold` | 主段 `0.98·vT`。 | 按心率／体感。 |
| `vo2max` | 主组 180 秒取 `min(v(600), 1.12·vT)`，240 秒取 `min(v(720), 1.12·vT)`。 | 主组按步骤体感和工作／恢复时长执行。 |
| `race_pace`、`race_wakeup`、`goal_event` | 延续该课型的比赛评估与目标配速逻辑。 | 延续该课型的缺证据行为。 |

按以下规则确定是否写入配速信号。

- **轻松课**要求 `fresh` 或 `aging`，跑力至少 `preliminary`（可为 `established`），没有待确认变化，且 `A` 为正、有独立日常证据，`vT` 有有效日常参考。若候选低于 `0.76·vT`，使用心率／体感。恰等于下限时允许发布。日常证据须能追溯至有效的日常心率观测。`preliminary` 允许给轻松参考。逐日留一稳定性检查目前只对 `established` 运行，轻松课文案无需声称已通过此项检查。界限只用于决定是否展示建议，跑者无需为达到配速下限而加速。
- **节奏、阈值和间歇**要求 `established`、`fresh` 或 `aging`、无待确认变化，且阈值维度有 `supported` 证据。间歇额外要求速度维度有直接 `v6` 证据。`supported` 使用 `Params.V6`，`estimated` 且依据为 `speed_test_shape_prior` 时使用速度维度 `Range.Low`，缺少有效保守端时按步骤体感。这里的 `speed_test_shape_prior` 已有短时测试观测，只有曲线形状依赖先验。仅有 `speed_shape_prior` 或 `lower_bound_only` 时不发布间歇配速。对同一有效锚点，验收阈值课候选 `0.98·vT` 落在乳酸阈值模型已发布的 `trainingSpeedRange` 内。该项核对复用现有跑力曲线，阈值心率的可用性单独判断。[现有阈值训练范围](/Users/ta/RAI/apps/server/internal/lactatethreshold/calculate.go:98)
- **间歇时长**从定稿的工作组 `Step.DurationS` 选择。`v(600)`、`v(720)` 使用现有 `Curve.Speed` 的 360–2400 秒段，按上述规则选定 `v6` 锚点。只在锚点、曲线和主组时长有效，且候选速度严格大于 `1.03·vT` 时给配速。其他主组时长先用体感。短间歇的主组由配速或步骤体感指导，首版省略该课的数字心率目标。
- **缺值和显示**。回包的配速在最后一步四舍五入为秒/公里，沿用 `120–1800 s/km` 校验。有限正值才参与换算，越界候选按缺值处理。沿用其他课型现行心率参考和目标。恢复课用原因码 `pace_target_effort_based`，证据不足用 `pace_target_unavailable`，客户端根据实际是否有 `targetHR` 提示按心率或体感。依据不足时通过既有课表的时长与训练量路径生成课次。旧 App 从会话数值和既有步骤、备注获取指导。新 App 按生效课次展现，显式清空配速、手工改写配速、改时长导致步骤移除、调整课型或覆盖备注时，提示同步反映最终内容。

合成算例中，阈值 4:15/km、`A=3.25 m/s`、速度维度为 `supported` 且 `Params.V6=4.40 m/s`。相同证据下，轻松约 5:08/km，长跑轻松段约 5:11/km，节奏约 4:40/km，阈值约 4:20/km，180 秒和 240 秒间歇分别约 3:54/km 和 3:57/km。单独验收保守端分支。同一阈值下，若 `estimated/speed_test_shape_prior` 的 `Range.Low=4.00 m/s`，两种主组候选均达不到发布下限。 [能力曲线](/Users/ta/RAI/apps/server/internal/runfitness/fit.go:10) · [现有主组规格](/Users/ta/RAI/apps/server/internal/training/v4_library.go:59)

## 4. 实施顺序与契约

| 顺序 | 实施点 | 验证产物 |
| --- | --- | --- |
| 1 | 在 `runfitness` 从既有 `State` 派生 `pace-zones/4` 五区参考，独立实现有版本的 `training-pace/1` 课型配速策略。跑力状态、锚点和证据可复用。两个策略各自集中定义常量和哈希。 | 同一输入可重放，复盘边界与课表配速分开测试。 |
| 2 | 将 `workoutdetail` 的速度分类器改为按已知 profile 版本读取区数和内边界。复用现有速度支持，旧六区和新五区各自校验顺序和连续性。从日发布及读时回放调用同一个参考解析入口。 | 预计算与读时结果一致，支持历史无发布、跨午夜与补传。 |
| 3 | 在 `training_input.go` 从有界历史内最新的干净日跑力读取课型候选，在现有冻结 `Context` 中记录 `paceTargetPolicy`、策略哈希和带来源发布身份的配速信号。`v4_generator.go` 和 `v4_library.go` 在最终课型／步骤确定后应用信号。提升 generator revision，未知版本或证据不足时走已有缺值语义。 | 生成可重试，过去课次和用户锁定／覆盖按现有合并合同保留，未来可调整课次可用新目标。 |
| 4 | 增加可选 API 字段，接入新版 iOS，最后在隔离环境验证候选模型栈。 | 旧客户端、新客户端和前一模型栈均有测试覆盖。 |

**日发布选择与冻结。** 现有查询把 `scope_key` 固定成生成当天，且把生成日写入信号的 `Day`。新策略按数据集日历在生成时刻及以前查找同一已验栈的最近干净发布，可以复用按一组日期 scope 查询的实现。查询有界，首版以现有日常证据窗口（42 个本地日）为上限。跑力实际发布日期、run ID、generation、栈和 manifest、策略哈希随来源冻结，计划评价日另存。没有干净结果时照常生成时长和体感。最近干净发布明确冲突、缺证或过期时采用这次结论，避免继续向前搜到旧的“可用”结论。发布身份、日期或内容哈希校验失败走现有技术错误路径。[现有训练查询](/Users/ta/RAI/apps/server/internal/storage/postgres/training_input.go:350) · [按日期读取已验发布](/Users/ta/RAI/apps/server/internal/storage/postgres/run_fitness_read.go:30)

较早发布仍须在生成日按日历重评。尤其要区分整体 `fresh` 与用于阈值、间歇的直接观测是否仍在相应证据窗口内。发布日尚有效、生成日刚过期的唯一短测，不能继续签发间歇。若跨日复用时无法确认对应直接证据仍然有效，该课型按缺值处理。生成日的证据判断和数值随上下文冻结。

### 4.1 API 和兼容

- `GET /v2/workouts/{id}/pace-analysis` 在现有 `paceAnalysis` 内增加可选 `fiveZoneReview`，包含 `policyVersion: "pace-zones/4"`、`summary: WorkoutZoneSummary` 和该结果自己的 `reference: PaceReference | null`。该 `summary` 的 `paceZonePolicyVersion` 同为 `pace-zones/4`。旧客户端仍可读取 `personal`、`reference`、`absolute` 和原 `defaultView`。新版客户端在字段存在时使用五区，包括不可用状态，字段缺失时读取旧六区。五区对象存在且版本已知时，`summary` 必填且非空，失败也填写其 `paceZonePolicyVersion` 和具体状态。存在但版本未知时提示版本暂不支持，保留已识别的详情其余部分。参考可用、速度不可用时保留参考与五条边界，`paceExposure=[]`。锚点不可用时 `reference=null` 且无占比行。主详情的 `/detail` 保留独立加载逻辑。
- `runningFitness.value` 可选增加 `paceProfile`，包含 `policyVersion`、`status`、`validUntil`、`reasonCodes` 和 `zones`。锚点可用时，`status=available`，区间恰为五条并分别标出统一的 `supported` 或 `estimated`。缺证、冲突、过期时，`status` 使用第 2.1 节原因，区间为空。从与跑力相同的已验发布状态派生，边界字段沿用 `WorkoutZoneSummary` 区间的单位和可空语义。旧 `zones` 仍服务旧 App。统计页 `distance-zones/v1` 继续表达固定绝对配速档，避免把固定档位误作个人五区。
- 课表仍走现有 `Session` 合同，新增的策略身份进入冻结生成上下文。在新栈生成 v4 时始终写入 `paceTargetPolicy`，包括零条有效配速信号的情况。信号按课型命名，间歇分别冻结 180 秒和 240 秒主组候选。冻结上下文没有新策略时识别为既有语义，保留 `training_plan/v3` 及此前 v4 计划结果的读取。已知策略但零信号，或读到未知非空策略时，停用自动课型配速，不再拿旧分区中点补位。v3 在新栈上继续生成时也保留自己的旧版信号。比赛配速与成绩预测走原有信号路径，覆盖完赛、目标偏快被能力封顶、缺预测、比赛日本人自定目标四种情况。
- iOS 五区文案按版本映射。`ProductViews` 和 `RunningFitnessComponents` 读取五区并格式化慢端／快端开放区间，冲刺卡读取 `v90s` 及其支持状态。`WorkoutDetailView` 使用对应参考的版本、区间和覆盖率。`FitnessTestViews` 的测前测后以 `vT`／`v6` 与成绩预测为主，旧 Z4／Z5 对比行只按六区解释。测试入口、复测提醒和指引也采用同一语义。新五区的 Z5 起点取决于 `vT`，六分钟测试直接提供 `v6` 证据，可影响间歇目标与 5 公里预测。[现有测前说明](/Users/ta/RAI/ios/RAI/Sources/ProductCore/FieldTest.swift:314)`TrainingViews` 按最终 `focus`、步骤与实际存在的目标显示轻松段、主段和回退方式。详情卡和覆盖率摘要共用一次版本选择，缺证显示「暂无」，有分类分母时才能把空区显示为 0%。同步校正跑力说明页中“可排课区间”的旧描述。[现有覆盖率取值](/Users/ta/RAI/ios/RAI/Sources/ProductCore/WorkoutDetail.swift:32) · [现有训练文案](/Users/ta/RAI/ios/RAI/App/MetricsExplainerView.swift:24)
- 实现时更新 [OpenAPI](/Users/ta/RAI/contracts/openapi-v2.yaml)、[契约变更记录](/Users/ta/RAI/contracts/CHANGELOG.md)、[API 文档](/Users/ta/RAI/docs/API.md) 和 [当前架构](/Users/ta/RAI/docs/ARCHITECTURE.md)。

### 4.2 模型发布和回退

给 `workout_pace_review` 派生组件分配 v2 产物身份，候选 manifest 固定五区／课型规则哈希及版本。发布读路径按已验 stack、manifest 和产物版本选协议，保留上一 release 的读口径。将当前 release 留在 [冻结版本表](/Users/ta/RAI/apps/server/internal/modelrelease/releases.json)，新配速结果以新候选发布为准。复盘缓存身份纳入实际参考、策略哈希和签发栈，禁止拿旧缓存伪装新结果。

服务端按 release 的组件 version、schema 和发布族读取，经校验后使用。候选栈命中五区 v2 产物且其内容损坏或签发身份错误时，明确报错。缺少可安全复用的产物时走同版回放，包括尚无发布、跨午夜无条目、以及重算可能影响本次参考或采样的情况。候选尚未启用时不向 active 旧栈响应附上五区字段。维护上一版时同时验证“旧产物命中”和“旧产物缺失、按旧策略回放”两条路径。已有日发布的 `stale_from` 优化仍要求最早影响时间严格晚于完跑时刻，等于完跑时刻必须重取。

iOS 内存及磁盘缓存按其签发版本展示。同步补入本次速度、修改会影响本次参考的既往跑步或标注、切换栈后均能重新得到适用结果。刷新失败时有缓存可标为上次结果，缓存缺失保留独立加载状态。现有轮询仅从训练分析字段的变化决定是否重取配速，需覆盖“分析状态相同、复盘输入有变”的情况。[现有缓存与轮询](/Users/ta/RAI/ios/RAI/App/ProductModel.swift:767)

既有六区产物和已生成课表按原版本读取。切到候选栈后，新 App 可按五区策略查看历史跑，参考仍截在当次跑前／跑后，前后两版结果按各自口径解释。读时回放覆盖没有预计算产物的日期，候选准备复用现有有界历史回填。一致性验收仅操作合成隔离数据。实际启用后若需回退，切回上一模型栈，后续可调整课次按该栈策略生成，已有发布和用户覆盖留作审计。日模型 Worker 只接受与自身构建匹配的栈。隔离回退验收须覆盖旧产物可读，以及匹配旧栈的 Worker 能完成后续日任务，两项分别检查。[Worker 栈校验](/Users/ta/RAI/apps/server/internal/storage/postgres/model_stack_worker.go:99) [模型清单](/Users/ta/RAI/apps/server/internal/modelmanifest/manifest.go) · [发布选择](/Users/ta/RAI/apps/server/internal/storage/postgres/workout_detail.go:1483)

## 5. 验收清单

| 验收项 | 通过条件 |
| --- | --- |
| 分区公式 | 4:15/km 合成阈值复现表中边界。每个切点前、等于、超过均归入正确区。5 行完整，首尾开放用 `null`，快速活动无需 `v90s` 即可归 Z5。 |
| 缺证与质量 | 估计、竞赛参考、过期、非法锚点和阈值冲突返回匹配的状态。暂停、缺采样、重叠冲突、速度跨界的合成时长与距离守恒，零占比和未分类可区分。 |
| 历史复盘 | 跑前参考排除目标活动和未来证据。跑后估计来源明确。旧六区字段可以解码。新产物与同版读时回放等价，包含跨午夜、历史无预计算和补传重算。 |
| 课型与降级 | 表中合成配速可复现，180/240 秒间歇各取相应目标。仅有先验 `v6`、跑力变化待确认、候选速度未超过 `1.03·vT` 的间歇均按体感。保留比赛目标、过去课次与手动覆盖。发布失败可回滚，相同冻结上下文重试结果一致。 |
| iOS | 跑力页和详情显示与版本相符的区间名和单端边界，五区缺证与旧客户端回退可见。训练页将轻松参考、主段目标、体感回退呈现给相应课型。 |
| 性能 | 在 `TestModelPerfRealistic` 增测 `WorkoutPaceAnalysis` 预计算命中和读时回放，以同一台 Mac、同一合成数据和轮次对比变更前后。按日发布、已发布命中、强制回放分别统计，给出样本数、冷暖缓存条件与 p50/p95。以路径标识确认确实命中或回放，核对目标跑只构建一次复盘速度信号，每个必要截点只构建一次完整跑力状态。耗时超过基线重复测量的波动范围时，复测并用 Worker 的 `model_stack_execution.phases_ms` 与读接口阶段计时定位。 |

以下合成用例用于检验容易混淆的情形。

| 情形 | 期望结果 |
| --- | --- |
| 昨天有有效发布。分别令今天无发布、今天已发布冲突状态 | 前者使用昨天的来源身份和今天的评价日。后者保留冲突，课型配速为空。 |
| 分别构造旧六区快端冲突但阈值有效、跑前参考有效但本次全程无速度 | 前者可生成五区。后者保留跑前参考和边界，展示缺速度，用例确保没有触发跑后拟合。 |
| 分别构造仅另一场同时结束的训练贡献跑后阈值、补传一场结束晚于开跑的训练 | 前者标为跑后估计且本次贡献为假。后者不得进入跑前参考。 |
| 5:11/km 轻松段、另有 4:35/km 专项主段，再分别去掉其中一个信号 | 两个数字各归其段。只有一个数字时，其余时段按步骤或有效心率执行。修改时长去掉步骤后，界面不再显示主段指令。 |
| 分别构造新栈 v4 零候选但混有旧区中点、仅有先验 v6、有短测且估计的保守端可用 | 前两种按相应课型降级，第三种按保守端公式计算。另测恰等于及略高于 1.03 · vT 的发布决定。 |
| 新旧 App × 新旧栈，同一跑步先读旧缓存再切新栈、再回滚，已打开页面补入速度 | 卡片和覆盖率摘要均跟随同一结果。新旧冻结上下文、过去与用户覆盖课次、比赛配速均能按各自身份读取。 |

以上为修订建议和合成验收设计，42 个本地日为建议的查询上限。以下为后续实施的验证命令。定向 PostgreSQL 用例扩展到五区产物、两代读取和课表冻结上下文，再执行对应测试。

```bash
scripts/local/test.sh unit ./internal/runfitness ./internal/workoutdetail ./internal/training ./internal/storage/postgres ./internal/modelmanifest ./internal/modelrelease
scripts/local/test.sh integration -run '^(TestPaceZonesV2ReadsInstantSpeedBeforeWorkoutPublication|TestPaceReviewPrecomputedByDayReleaseMatchesReplay|TestTrainingPlanV4PublicationRollbackAndRetry|TestTrainingPlanV4RecordsFrozenContextParameters)$' ./integration
scripts/local/test.sh integration -tags=integration,modelperf -run '^TestModelPerfRealistic$' -v ./integration
scripts/local/test.sh swift
xcodebuild build-for-testing -project ios/RAI/RAI.xcodeproj -scheme RAI -destination 'generic/platform=iOS Simulator' CODE_SIGNING_ALLOWED=NO
scripts/local/test.sh simulator
scripts/local/test.sh training-ui
scripts/local/test.sh gate
```

`gate` 覆盖 Go race、vet、依赖边界和隔离 PG18 管理迁移测试。复盘和训练链路另以实际 API／Worker／隔离 PG18 验证。阈值比例和课型系数的验收范围为模型行为，后续个体数据标定是独立工作。
