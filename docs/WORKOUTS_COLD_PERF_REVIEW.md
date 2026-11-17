# 冷计算 `workouts` 阶段性能审查与优化方案

日期：2026-11-17　基线提交：`e39492a`（模型栈 `rai-v2-d9ce278e…`，迁移 66）

范围：日模型栈 `computeModelStackDay` 中 `analysis.Mark(ctx, "workouts")` 之前的工作，即 `stackWorkouts`（`apps/server/internal/storage/postgres/model_stack_inputs.go`）及其调用的 `loadWorkoutFeatureFacts`、`wf.Normalize`、`wf.ComputeNormalized`、`wf.BuildHRExposure`。

本文只是审查和方案，**没有改动任何代码**。下文所有数字都来自合成夹具（`TestModelPerfRealistic`、`BenchmarkFoundationStages` 及一次性探针），不涉及真实健康数据。

---

## 0. 实施状态（2026-11-17，未提交、未部署）

已实现 **P0** 与 **P1**（不含 P1 中的墓碑 CTE 简化、按 kind 预分组信号）：

- P0：采用方案 B。`stackWorkouts` 在本栈没有当前代数的行时，用 `LEFT JOIN LATERAL` 取其他栈同代数、同特征合同的最新行（Go 侧照常做合同校验）；发布事务开头 `copyWorkoutCaches` 用 `INSERT … SELECT` 把借用行（特征含 effort 点、暴露、VO₂/训练效果缓存，不含负荷）复制到本栈；`loadEffortPoints` 按 (栈, 训练) 成对读取。没有新迁移。
- P1：`wf.ComputeWithExposure` 让特征与暴露共用一次时间线、HR 信号和 `InputHash`；Power/Steps 等信号按 kind 只建一次；`wf.StackID()` 只算一次；加载器按完整来源（区分 nil 与空 device）记忆 `wf.NewSource`。

验证：

| 检查 | 结果 |
| --- | --- |
| `TestComputeWithExposureMatchesSeparatePaths`（11 种变体，新旧路径输出 JSON 字节相同） | 通过 |
| 新增 PG18 集成 `TestFeatureCacheReusedAcrossModelStacks`：借用行逐字节复用、训练效果与原发布相同、effort 点从借用栈读取、合同不同则重算 | 通过 |
| 受影响 PG18 集成（模型日栈、单次缓存、训练效果、乳酸阈值、配速复盘、新鲜度等） | 通过 |
| `scripts/local/test.sh gate` | 通过 |
| `TestModelPerfRealistic`（同机，未开 profiling） | cold `workouts` **31.7 s → 24.9 s**（cold P50 35.1 s → 28.0 s），cold 累计分配 19.16 GB → 14.65 GB；warm 基本不变（P50 790 → 863 ms，P95 2593 → 1013 ms，样本小、波动大） |

### 第二轮（同日，未提交、未部署）：P2 部分 + P3a/P3b

逐条 SQL 实测（临时探针，10 次 60 分钟合成跑步，每条跑步的平均值）：样本 4938 行，服务端 18–20 ms；**序列分块查询返回 0 行却要 17–20 ms**（为了找封存序列，把全部样本重新 join 一遍）；路线点 3601 行，3.7–4.7 ms；v6 整包传输 478 KB，客户端 2.9 ms；其余各条都在 0.6 ms 以内。

实现内容：

- **P2（部分）**：序列分块只按样本查询已拿到的 sealed `series_id` 读取（`series_uploads` 在数据集内 `series_id` 唯一，结果集与顺序和原来的 join 相同），没有序列时不查询。批量加载、v6 来源投影还没做。
- **P3b**：`Normalize` 的 JSON 往返深拷贝改为 `copySnapshot` 直接复制。只要输入里有往返会改动或拒绝的值（非有限数、非法 UTF-8、非法原始 JSON），就退回原来的往返路径。测试对比了两种路径下完整 `Normalize` 的结果（`reflect.DeepEqual`，包括 nil 与空切片的区别）。
- **P3a**：为 `Quantity`、`RoutePoint`、`FactRef`、`Route`、`Series`、`[]FactRef` 和整个快照写了专用编码器，输出与 `encoding/json` 逐字节一致；`unique()` 的去重键和 `digest()` 用它们生成。遇到需要转义的字符串或原始值、非有限数时，回退到 `json.Marshal`。差分测试覆盖 5 万组随机值（含边界浮点和需转义的字符串）以及真实形态的快照。

| 检查 | 结果 |
| --- | --- |
| `TestFastJSONMatchesEncodingJSON`、`TestUniqueAndDigestUnchangedByFastKeys`、`TestCopySnapshotMatchesRoundTrip` | 通过 |
| `BenchmarkFoundationStages/45m` | normalization 41 ms → **8.2 ms**；total 79 ms → **35 ms**；产物 69 817 字节不变 |
| `scripts/local/test.sh full`（race、vet、sqlc、全量隔离 PG 回归） | 通过 |
| `scripts/local/test.sh gate` | 通过 |
| `TestModelPerfRealistic` | cold `workouts` 24.9 s → **17.9 s**（最初 31.7 s）；cold P50 28.0 s → **20.9 s**；cold 累计分配 14.65 GB → **11.0 GB**；warm P50 747 ms |

剩余的冷算耗时还没有重新做 profile。已知的有：每条跑步约 25 ms 数据库时间（样本、路线），124 条约 3 s；`BuildSignal` 里 readings 的去重仍走反射 JSON；整包 v6 载荷仍然整体读取和解析；后台 GC。下一步应先重新 profile，再决定做批量加载（P2-1）、v6 来源投影（P2-2），还是并行计算（P4）。

### 第二轮之后重新 profile（同日）

`TestModelPerfRealistic` 加 CPU/内存/block profile：cold `workouts` 17.2 s，其中 `stackWorkouts` CPU 约 8.9 s/次。另外临时在循环里加了子阶段标记（测完已撤回），墙钟拆分如下：

| 子阶段（每次冷算） | 墙钟 | 其中 CPU | 说明 |
| --- | --- | --- | --- |
| 加载器 SQL + 行解码（`loadWorkoutFeatureFacts` 到 `Normalize` 之前） | **9.5 s** | ≈2.5 s | **≈7 s 在等 PG**，约 56 ms/条；124 条跑步的库比 10 条的探针库慢约一倍（样本查询每条跑步做约 4900 次 `health_samples` 索引查找，测试集群 `shared_buffers=64MB`） |
| `Normalize` | 2.1 s | ≈1.5 s | metadata `canonicalRaw` 0.6 s，`unique` 0.8 s |
| `ComputeWithExposure` | 6.2 s | ≈4.7 s | 余下是 GC |

CPU 热点（每次冷算）：

| 热点 | CPU | 原因 / 改法（都要求结果逐字节不变） |
| --- | --- | --- |
| `runFitnessFeatures` → `bestWindow` | 0.83 s | 每找到更优窗口就把整个窗口扫一遍求最大间隙，速度逐渐上升时退化为 O(n·d)。改成单调队列求滑动最大值 |
| `BuildSignal` | 1.4 s | `unique(readings)` 仍走反射 JSON（0.69 s）；`unique([]string)`（0.23 s）；边键 `fmt.Sprintf`（0.18 s）。给 reading 和 string 加专用键 |
| 快照 `Hash` + refs `digest` | 0.8 s | 另外**累计分配约 2.4 GB/次**：缓冲从 64 KB 起翻倍增长。改成边编码边写入 SHA-256 |
| `canonicalRaw`（每个样本的 metadata） | 0.6 s | 对 `{}`、`null` 等已经规范的常见值直接返回 |
| `MarshalArtifact()`（只做校验） | 0.47 s | 保留字节给发布写入，或只做大小检查 |
| `workoutImportSources`（v6 整包解析） | 0.35 s | v6 来源投影（P2-2） |
| pgx 行读取 | 1.5 s | 数据量本身 |

结论与建议的下一步（按收益排序）：

1. **把加载与计算重叠（流水线 + P4）**：`pgx.Tx` 只能串行查询，但第 i 条的特征计算可以和第 i+1 条的 SQL 同时进行。计算有约 6 s，可以几乎全部藏到约 9.5 s 的加载后面；再用有界 worker 并行计算，`workouts` 预计降到约 10 s（大致等于加载时间）。约束：结果按原顺序收集，失败隔离不变，限制同时在内存中的快照数。
2. **CPU 小项（逐字节等价）**：`bestWindow` 单调队列、`BuildSignal` 专用键、哈希流式写入、`canonicalRaw` 快速路径，合计约 2.5 s CPU，GC 压力也会明显下降。做完流水线后，它们决定计算一侧能不能完全藏住。
3. **数据库一侧**：剩下的大头在单条样本查询本身的执行时间（逐行索引查找），把查询合并成批量只能省掉约 1500 次往返（本机约 0.2 s），**收益有限，P2-1 降级**。真正要降低这部分，需要先在接近真实规模的库上看执行计划（缓冲命中、`workout_samples` 可见性图导致的 heap fetch、`series_uploads` 连接条件只用到 `dataset_id` 的计划风险），再考虑索引或存储形态调整。这些都涉及迁移，需单独评估。
4. 测试集群 `shared_buffers=64MB`，比生产环境小，等待时间的绝对值不能直接外推到线上。

### 第三轮（同日，未提交、未部署）：流水线 + CPU 小项

- **流水线**：`stackWorkouts` 仍在事务上逐条加载，加载好的快照交给有界 worker（`min(4, GOMAXPROCS/2)`，任务通道容量同为 worker 数，限制同时在内存中的快照数）计算特征与暴露。全部完成后按训练顺序应用结果：失败隔离、取消、VO₂ 原始点预算（2 000 000）和首个技术错误的判定与原串行循环相同；已保留的点数超出预算时停止继续加载。
- **`bestWindow`**：每次改进都重扫窗口求最大间隙，改为单调队列求滑动最大值；与旧实现在 300 组随机序列（含逐秒上升的最坏情况）上逐字段相同。
- **`BuildSignal`**：reading、`string`、`Reason` 的去重键走专用编码器（与 `encoding/json` 逐字节一致）；边键改用 `strconv` 拼接（与原 `fmt.Sprintf("%s:%d:%t:%.17g")` 逐字节一致，含 ±Inf、NaN、-0）。
- **哈希**：`digest` 边编码边写入 SHA-256，不再构建整份文档。
- **`canonicalRaw`**：`{}`、`[]`、`null`、`true`、`false` 直接返回副本。

| 检查 | 结果 |
| --- | --- |
| 新等价测试：`TestSpanKeyMatchesSprintf`、`TestReadingAndStringKeysMatchEncodingJSON`、`TestFastDigestMatchesJSONDigest`、`TestBestWindowMatchesRescan`、`TestCanonicalRawFastPath` | 通过 |
| `workoutfeatures`、`storage/postgres` 单元测试（`-race`） | 通过 |
| 受影响 PG18 集成测试（`-race`，含跨栈缓存、单次缓存、模型日栈、训练效果、乳酸阈值、配速复盘） | 通过，无数据竞争 |
| `scripts/local/test.sh full`、`gate` | 通过 |
| `BenchmarkFoundationStages/45m` total | 35 ms → **26 ms**，分配 38 MB → **22 MB**，产物字节不变 |
| `TestModelPerfRealistic` | cold `workouts` 17.9 s → **11.6 s**；cold P50 20.9 s → **14.5 s**；cold 累计分配 11.0 GB → **7.7 GB**；warm P50 723 ms |

**累计效果**（同一夹具，最初 → 现在）：cold `workouts` 31.7 s → 11.6 s（−63%），cold 日栈 P50 35.1 s → 14.5 s，cold 累计分配 19.2 GB → 7.7 GB。此外，只改其他模型的发布不再触发特征冷算（P0）。

剩下的时间基本是加载一侧（每条跑步约 56 ms 的 PG 执行加约 20 ms 的行解码与 `Normalize`），计算已基本藏在加载后面。再往下要靠数据库一侧：先在接近真实规模、合理 `shared_buffers` 的库上看样本查询的执行计划，再评估索引或存储形态的迁移（见上节第 3 条）。

### 第四轮（同日，未提交、未部署）：冷 `publish` 复用特征 JSON

profile 显示：每次冷算的 `publish` 阶段 CPU 约 0.55 s，其中缓存写入的 `featureJSON` 约 0.45 s，`Exec` 约 0.1 s；墙钟 1.6 s 的其余部分是 124 条 INSERT 等 PG。暴露 JSON 很小（每条约 8 µs），成本几乎全在特征 JSON（60 分钟合成跑步每条约 2.5 ms）。

- `wf.ComputeWithExposureArtifact` 返回计算时 `MarshalArtifact()` 校验用的 `json.Marshal(f)` 字节（已删除的训练返回 nil）；`stackWorkouts` 把它带到 `workoutResultRow`，缓存写入直接使用，没有时才回退 `featureJSON`。
- 等价性：`json.Marshal(f)` 与发布时的 `json.Marshal(&f)` 相同（包内及依赖中没有指针接收者的 `MarshalJSON`），由 `TestComputeArtifactBytesMatchFeatureJSON` 覆盖。计算之后特征不会被原地改写：临时在写入处加了“重新序列化并比对、不一致就 panic”的断言，完整集成测试全部通过且从未触发，之后已删除。

| 检查 | 结果 |
| --- | --- |
| `scripts/local/test.sh full`、`gate` | 通过 |
| `TestModelPerfRealistic` | cold `publish` 1606 ms → **1336 ms**；cold P50 14.5 s → **14.0 s**；cold `workouts` 11.2 s（与上轮持平，在波动范围内） |

剩余约 1.3 s 主要是 124 条单独的 INSERT（每条带约 70 KB 特征 JSON，PG 要解析 jsonb 并 TOAST 压缩）。

### 第五轮（同日）：缓存写入合并为批量 INSERT —— 无可测收益，已撤回

试过把新算出的特征写入合并成 `INSERT … SELECT FROM unnest(...)`（每批不超过 8 MiB，逐行语义不变，并加了 PG18 集成测试）。`TestModelPerfRealistic` 测得 cold `publish` **1491 ms**，上一轮 1336 ms（各 n=2，在波动范围内），说明没有可测收益。这次改动和它的测试**已全部撤回**，代码回到第四轮的状态（保留复用特征 JSON 字节）。撤回后相关 PG18 集成测试与 `gate` 通过。

结论：往返次数不是瓶颈。冷 `publish` 的时间在 PG 一侧：解析约 10 MB jsonb、TOAST 压缩、写 WAL、提交时 fsync，合并语句省不掉。要进一步降低，只能减少写入量（比如不重复存储已经发布的内容，或缩小特征 JSON），这属于存储形态调整，需要单独评估。

说明：第一轮的性能测试清空的是**本栈**的缓存，那时不存在其他栈的行，所以 24.9 s 只体现了 P1 的效果；P0 的效果（换栈后 0 次冷算）由上面的集成测试证明，没有可比的耗时数字。没有做真机或部署验收。

---

## 1. 结论摘要

本次在本机用 `TestModelPerfRealistic`（124 次合成跑步，平均约 60 分钟，每次约 4900 个量样本 + 3600 个路线点）带 `-cpuprofile/-memprofile` 复测：冷日栈 P50 35.05 s，其中 `workouts` 阶段平均 **31.68 s（90%）**，累计分配 19.16 GB，与 `docs/MODEL_REVIEW.md` §7.3 的基线（33.17 s / 91%）一致。

拆开每次冷算的 `workouts`（≈31.7 s 墙钟）：

| 部分 | 每次冷算 | 占比 | 性质 |
| --- | --- | --- | --- |
| 不在 CPU 上（等 PG 执行与传输） | ≈11.6 s | 37% | 每条跑步 12 条串行 SQL，含两次整包 v6 载荷 detoast |
| `Normalize`（JSON 往返深拷贝 + 逐元素 JSON 去重） | 6.0 s | 19% | 纯开销 |
| v6 来源表：**逐样本重复构造同一个 `Source`** | 3.6 s | 11% | 纯开销，修起来最简单 |
| `Hash()` 整快照序列化 ×2 | 2.5 s | 8% | 一半是重复计算 |
| pgx 读取行 | 1.6 s | 5% | 数据量 |
| 真正的特征算法（时间线、路线坡度、窗口、跑力、effort、信号） | ≈3.5 s | 11% | 真实工作 |
| 其他（refs 去重/摘要、产物校验序列化、加载器解码等） | ≈2.9 s | 9% | 大部分可削减 |

结论：

1. **真正的算法只占约 11%**。冷算慢在 JSON 反射序列化、重复计算、逐条串行 SQL 和整包载荷读取，不在公式。不需要重写特征算法。
2. **最大的杠杆不在“算得更快”，而是“别再算”**：特征缓存 `model_workout_results` 以**模型栈 ID** 为主键的一部分，而任何模型（哪怕与特征无关）发布都会换栈 ID，导致全部历史跑步冷算。改成按特征合同键控后，大多数发布将不再触发冷算（见 §3、P0）。
3. 纯 Go、字节等价的去重复项（P1）可以去掉每次冷算约 5 s CPU，几乎没有风险；批量加载与不读整包（P2）针对约 11.6 s 的数据库等待；替换逐元素 JSON（P3）再去掉约 8 s。全部做完后，冷算估计能降到 5–8 s（§5），需要实测确认。

---

## 2. 冷路径到底做了什么

`stackWorkouts` 先用一条 SQL 取出窗口内（186 天、最多 `vo2.MaxWorkouts` 条）跑步，并 LEFT JOIN `model_workout_results`。命中条件是 `fact_generation` 相同且特征合同（`wf.Schema`、`wf.StackID()`、`RunFitnessPolicy`、`EffortPolicy`、`ExposureSchema`）一致。未命中时，**逐条串行**执行：

| 步骤 | 代码 | 每条跑步的工作 |
| --- | --- | --- |
| 1. 加载事实 | `stackRaw` → `loadWorkoutFeatureFacts`（`feature_input.go`） | 12 条 SQL：workouts、workout_imports（observation）、workout_imports（v6 整包）、enrichments、statistics/events/activities 各 1 条、samples⋈health_samples⋈series_uploads、series_chunks、route_points、未封存路线、墓碑 CTE |
| 2. v6 来源表 | `workoutImportSources` → `WorkoutBundleV6SourceTable` | 取回**整个原始上传载荷**（约数百 KB），重新解析所有 stream 并为每个样本重算 `V6FactUUID`（SHA-1） |
| 3. 归一化 | `wf.Normalize` | 整个快照 `json.Marshal` + `json.Unmarshal` 深拷贝；每段 metadata `canonicalRaw`（解码再编码）；对 Quantities、每条路线点、References 等每个切片调用 `unique()`——**每个元素一次 `json.Marshal`** 作为排序/去重键 |
| 4. 特征 | `wf.ComputeNormalized` | `s.Hash()`（整快照再 Marshal 一次 + SHA-256）；`unique(refs)` + `digest(refs)`（每个 FactRef 再 Marshal）；`BuildTimeline`（Pause + HR/Speed Signal + Route）；`effortFeatures` 里再建 Power/Steps Signal；`Dynamics` 里再建 Steps/Power/GCT/Stride/Vertical Signal；末尾 `MarshalArtifact()` 只做校验，结果丢弃 |
| 5. 心率暴露 | `wf.BuildHRExposure` | 再做一次 `BuildPause`、`BuildSignal(HR)`、`s.Hash()` |

每次 `BuildSignal` 都遍历全部 Quantities/Series，并对 readings 再做一次 `unique()`（逐元素 JSON），对每个 span 用 `fmt.Sprintf` 拼键。一条跑步冷算时 `BuildSignal` 共被调用 **10 次**（HR×2、Speed、Power×2、Steps×2、GCT、Stride、Vertical），`BuildPause` 2 次，整快照 JSON 序列化 **3 次**（Normalize 1 + Hash 2），另有 2 轮逐元素 JSON 去重。

### 2.1 一次性探针（纯 CPU，60 分钟合成跑步，3780 个量 + 3600 个路线点）

在 `workoutfeatures` 包内临时加基准、跑完即删，结果如下。当时与 profile 测试并行，绝对值偏高，但比例可信：

| 子步骤 | 耗时/次 | 分配/次 |
| --- | --- | --- |
| `Normalize` 合计 | 52.4 ms | 34.9 MB |
| 　其中 JSON 深拷贝往返 | 30.3 ms | 19.0 MB |
| 　其中 `unique(Quantities)` | 11.5 ms | 8.2 MB |
| 　其中 `unique(route points)` | 5.9 ms | 2.4 MB |
| `ComputeNormalized` 合计 | 51.7 ms | 44.0 MB |
| 　其中 `s.Hash()` | 11.7 ms | 5.4 MB |
| 　其中 `unique(refs)`+`digest(refs)` | 8.5 ms | 8.0 MB |
| 　其中 `BuildTimeline` | 7.6 ms | 6.7 MB |
| 　单次 `BuildSignal` | ≈1.9 ms | 1.8 MB |
| `BuildHRExposure`（含第二次 `Hash`） | 15.1 ms | 17.8 MB |

既有基准 `BenchmarkFoundationStages/45m`（未并行时）：`Normalize` 41 ms / 25.6 MB，`Compute` 合计 79 ms / 61 MB；时间线 3.9 ms，路线 1.7 ms，窗口 2.2 ms，产物序列化 1.9 ms。

**判断**：真正的算法（时间线、路线坡度、窗口、跑力、effort）合计不到 15 ms；其余是 JSON 反射序列化、重复哈希和重复构建。

### 2.2 真实负载 profile（`TestModelPerfRealistic`，整窗 124 次跑步）

profile 覆盖整个测试，其中有 4 次冷日栈（种子后首次 `runStackDay`，加上 `day_cold` 的 1 次预热和 2 次测量）。下表是 `focus=stackWorkouts` 的累计值除以 4，即**每次冷算**的数值。CPU 采样总计 176 s，测试墙钟 528 s。

| 调用路径 | CPU/次冷算 | 分配/次冷算 |
| --- | --- | --- |
| `stackWorkouts` 合计 | 20.1 s | 17.3 GB |
| ├ `loadWorkoutFeatureFacts`（经 `stackRaw`） | 12.2 s | 8.9 GB |
| │ ├ `wf.Normalize` | 6.0 s | 5.1 GB |
| │ │ ├ `json.Unmarshal`（深拷贝） | 2.1 s | 0.66 GB |
| │ │ ├ `json.Marshal`（深拷贝） | 1.2 s | 2.2 GB |
| │ │ ├ `unique(Quantities)` | 1.1 s | 1.0 GB |
| │ │ ├ `canonicalRaw`（metadata） | 0.65 s | 0.43 GB |
| │ │ ├ `unique(route points)` | 0.58 s | 0.30 GB |
| │ │ └ `unique(Routes/Series)`（整条路线再序列化一次） | 0.33 s | 0.54 GB |
| │ ├ `addSource` 闭包（`func2`） | **3.6 s** | **1.8 GB** |
| │ │ ├ `wf.NewSource`（`canonicalRaw` + `digest`） | 2.5 s | |
| │ │ └ `featureJSON(source.StableIdentity())` | 0.68 s | |
| │ ├ pgx `rows.Next`（网络读取） | 1.6 s | |
| │ ├ 加载器自身（JSON 解码、行组装） | — | 1.2 GB |
| │ └ `workoutImportSources`（重新解析 v6 整包） | 0.37 s | 0.26 GB |
| ├ `wf.ComputeNormalized` | 6.5 s | 6.2 GB |
| │ ├ `s.Hash()` | 1.3 s | |
| │ ├ `runFitnessFeatures` | 1.0 s | |
| │ ├ `BuildTimeline` | 0.95 s | |
| │ ├ `effortFeatures`（含再建 Power/Steps 信号） | 0.66 s | |
| │ ├ `BuildSignal`（Dynamics 5 种） | 0.65 s | |
| │ ├ `extractWindows` | 0.64 s | |
| │ ├ `unique(refs)` + `digest(refs)` | 0.83 s | |
| │ └ `MarshalArtifact()`（只做校验） | 0.43 s | |
| └ `wf.BuildHRExposure` | 1.43 s | 2.4 GB |
| 　├ `s.Hash()`（第二次） | 1.24 s | |
| 　└ `BuildSignal(HR)`（第二次） | 0.19 s | |

另外：

- 冷 `workouts` 墙钟 31.7 s − 本 goroutine CPU 20.1 s ≈ **11.6 s 不在 CPU 上**，主要是等 PG 执行与传输。本次没有拆分到单条 SQL（测试集群用完即删），批次 1 的细分阶段和 `pg_stat_statements` 才能给出精确分布。
- 后台 GC 在整个测试中占 23.8 s CPU，与每次冷算约 17 GB 的累计分配相对应；它主要占其他核，不直接计入墙钟，但会拖慢分配密集的路径。

**`addSource` 热点的原因**：v6 包只有一个顶层来源，所有样本都继承它。但 `loadWorkoutFeatureFacts` 在遍历 `table.Samples`（每条跑步约 4900 项）时，对每个样本都执行一次 `featureJSON(StableIdentity())` → `canonicalRaw`（JSON 解码+编码）→ `digest`（JSON+SHA-256），结果完全相同。按 `(bundleID, classification, descriptor bytes)` 记忆化即可，输出逐字节不变。

---

## 3. 最大的结构问题：特征缓存按模型栈 ID 分区

`model_workout_results` 主键是 `(dataset_id, stack_id, workout_uuid)`，`stackWorkouts` 用 `c.stack_id=$5` 连接，`$5` 是 `modelmanifest.StackID()` = `"rai-v2-" + 整个 manifest 哈希[:16]`。

manifest 中**任何**模型（恢复、准备度、VO2、乳酸阈值、训练效果、配速复盘……）的版本或 configHash 变化都会产生新 stack ID。CHANGELOG 显示 11-11 到 11-17 之间激活过 8 个不同的模型栈。每次激活加 365 天回填，**全部历史跑步都要冷算一遍**，尽管多数发布根本没有改动 `workoutfeatures`。

而缓存命中校验已经完整检查了特征合同（`f.StackID == wf.StackID()`、RunFitness/Effort policy、Exposure schema、`fact_generation`）。也就是说，特征和暴露的正确性并不依赖模型栈 ID，按栈分区只是存放位置，并不是语义要求。

已核对的依赖点：

- `stackRaw` 把 `ScopeKey` 设成 `model/<stack>/workout/<id>`，只用于墓碑 CTE 查找上次 `analysis_runs.lineage->'factRefs'`。而 `writeStackArtifact` 写入的 lineage 只有 `manifestSHA256/revision/date`，没有 `factRefs`，所以这个 CTE 实际只返回该 workout 自身的墓碑，与栈无关（顺带说明这段 CTE 是空转，可以简化）。
- feature/exposure 里的 `Generation`、`AsOf` 是计算时的作业值；现有 warm 路径本来就复用旧值，跨栈复用不会比现状更“旧”。
- `vo2_key`、`effect_key` 已经按内容键控；`load` 列才真正依赖栈（今日负荷），不能跨栈复用。

**这一项不需要让冷计算变快，而是让大多数发布根本不发生冷计算。** 它是收益最大的一项，应排第一。

---

## 4. 优化方案

按“收益 / 风险”排序。每项都标注是否**字节等价**（产物、`InputHash`、`FactManifestHash` 完全不变，不需要新特征合同）。

### P0 让模型发布不再触发特征冷算（字节等价，需迁移）

做法二选一：

- **A（推荐）独立特征缓存表**：新增 `workout_feature_cache(dataset_id, workout_uuid, feature_contract, fact_generation, source_epoch, feature, exposure, updated_at)`，主键 `(dataset_id, workout_uuid, feature_contract)`，`feature_contract = wf.StackID()+RunFitnessPolicy+EffortPolicy+ExposureSchema` 的摘要。`stackWorkouts` 改为连接这张表；`model_workout_results` 只保留按栈的 `load`、`vo2_*`、`effect_*`。`product_read.go`、`training_input.go`、`analysis_parameters.go`、`model_stack_caches.go`（effort points）中读 `r.feature` 的地方要一起迁移。
- **B（改动小）跨栈回退读取**：`stackWorkouts` 再 LEFT JOIN 一次 `model_workout_results p`，取同一 workout、`fact_generation` 相同、任意其他 stack 中最新的一行（`DISTINCT ON`/`LATERAL … ORDER BY updated_at DESC LIMIT 1`），先过现有的合同校验，命中后再写进当前栈。发布时 INSERT 的 JSON 写入仍有成本（冷 `publish` ≈1.6 s），也可以改成服务端 `INSERT … SELECT` 直接复制，不经过 Go。

验收：

- 真实隔离 PG18 集成测试：发布栈 S1 → 改一个非特征模型的 configHash 产生 S2 → S2 首日 `workouts` 阶段 0 次 `stackRaw`；改 `wf` 策略时必须全部重算。
- `fact_generation` 变化、墓碑、`workout_effort` 修订仍然失效。
- 迁移只加表/索引，不移动真实数据；旧栈行留给回滚。

### P1 去掉重复计算（字节等价，纯 Go，风险低）

| 项 | 改法 | 预计节省 |
| --- | --- | --- |
| **`addSource` 逐样本重复构造同一 `Source`** | 在 `loadWorkoutFeatureFacts` 内按 `(bundleID, classification, descriptor)` 记忆 `wf.NewSource` 结果；`featureJSON(StableIdentity())` 按来源记忆 | 每次冷算 ≈3.6 s / 1.8 GB |
| `Hash()` 算 2 次 | `ComputeNormalized` 返回或接受预计算的 `InputHash`；新增 `BuildHRExposureWith(s, pause, hrSignal, inputHash)`，由 `stackWorkouts` 复用时间线里的 Pause/HR Signal | 每次冷算 ≈1.4 s |
| Power/Steps Signal 算 2 次 | `effortFeatures` 与 `Dynamics` 共享同一个 `Signal`（按 kind 记忆） | ≈0.3 s |
| 不存在的信号也全量扫描 | `BuildSignal` 入口先按 kind 预分组 Quantities/Series（一次遍历建 `map[kind][]idx`），7 种信号不再各扫一遍全部样本 | 小 |
| 末尾 `MarshalArtifact()` 仅校验 | 保留字节交给发布写入（`featureJSON` 现在又序列化一次），或只做大小检查 | ≈0.4 s + 冷 `publish`（≈2.0 s）中的一次序列化 |
| `StackID()`/`RunFitnessPolicy()` 每次算摘要 | `sync.OnceValue` | 很小，顺手 |
| 墓碑 CTE 空转 | 查询直接按 workout 自身身份查 `entity_tombstones`；保留 lineage 解析时需先证明不会丢墓碑 | SQL 少一次 jsonb 展开 |

验收：现有 `workoutfeatures` 单测 + 新增“同输入新旧实现产物字节相同”的黄金测试（覆盖暂停、多来源冲突、缺 HR、室内、无路线、删除）。

### P2 加载路径批量化与瘦身（字节等价，涉及 SQL）

1. **整窗批量加载**：把 12 条/条跑步的串行查询改成对所有未命中 workout 一次性执行（`workout_uuid = ANY($2)` 后按 uuid 分组），或至少用 `pgx.Batch` 流水线。124 条跑步 ≈1500 次往返 → 12 次。
   - 内存：现在逐条加载、逐条释放 raw（只保留 VO2 窗口 76 天）。批量加载要分块（例如每 16 条一批），保持峰值可控，`rawPoints` 与 `2_000_000` 点预算照旧。
2. **v6 来源表不再取整包**：现在每条跑步取回整个原始上传载荷（数百 KB jsonb，PG 要 detoast/解压），再在 Go 里重新解析全部 stream、逐样本重算 SHA-1 UUID，只为得到“一个顶层来源 + 样本身份集合”。可以：
   - 在导入事务内把来源表投影存成小列（与“原始载荷原样入库”不冲突，属于派生投影；旧行回退到现有慢路径，不做数据迁移），或
   - SQL 只取 `payload->'source'` 和流的类型/数量，在 Go 端用 `V6FactUUID` 重建身份（避免解析数值）。
   - observation 查询的 `payload ? 'observation' AND payload->>'protocolVersion'…` 同样会 detoast 整包；可以加 `protocol_version` 生成列或部分索引。
3. **路线点**：现在每个点一行、12 列扫描。是否需要改存储形态，要看 profile 里 pgx 扫描与 PG 执行时间的占比，P2-1、P2-2 完成后再定。

验收：受影响的真实隔离 PG18 集成测试（特征加载、删除屏障、v3/v6 来源归属、`analysis_input_limit` 边界）+ `TestModelPerfRealistic` 前后对照。

### P3 替换逐元素 JSON（需要谨慎，分两档）

`unique()` 用 `json.Marshal(x)` 作为排序键，输出顺序就是 **JSON 文本的字典序**（例如数字 `"10" < "9"`）；`Hash()`/`digest()` 的输入也是 JSON 字节。这些顺序和字节会进入 `InputHash`、`FactManifestHash`，进而进入下游输入哈希。

- **P3a 字节等价**：为热点类型（`Quantity`、`RoutePoint`、`FactRef`、`BuildSignal` 的 `reading`、`transition`）手写 `appendJSON`，输出与 `encoding/json` **完全一致**（浮点格式照搬 `encoding/json` 的 floatEncoder 规则，字符串转义和 HTML 转义也一致），`unique` 和 `digest` 改用它，配合复用缓冲区。必须加差分模糊测试（随机值、NaN/Inf 拒绝、非法 UTF-8、`<>&`、极大/极小浮点）与 `json.Marshal` 对比。预计可去掉 `Normalize` 去重的大部分成本和两次 `Hash`。
- **P3b 去掉 `Normalize` 的 JSON 往返深拷贝**：改成显式深拷贝。往返有隐含语义：非有限浮点会报 `feature_invalid_input`，非法 UTF-8 会被替换成 U+FFFD，`RawMessage` 被重新规范化。显式拷贝必须逐条复现，否则就是合同变化。
- **备选：合同升级**：如果决定改用类型比较器排序、二进制摘要，就要提升 `wf.Version`（产生新特征合同，一次性冷算，所有 `InputHash` 改变）。有了 P0 以后，这种一次性冷算只发生一次，可以接受；但下游输入哈希会全部变化，需要在 CHANGELOG 记录。

### P4 并发（最后考虑）

冷算阶段每条跑步互相独立，可以在**数据库加载完成后**用有界 worker 池（例如 `GOMAXPROCS/2`）并行执行 `Normalize`/`Compute`/`Exposure`。约束：

- `pgx.Tx` 不能并发使用，只能并行纯计算部分；
- 结果按原顺序收集，失败隔离语义（`workoutFailure`）不变；
- 峰值内存 = 并发度 × 单条快照，要设上限；
- 先做 P1–P3，否则只是把浪费摊到多个核上。

---

## 5. 预期收益（估算，需实测确认）

以本次 profile 的每次冷算（`workouts` ≈31.7 s：CPU 20.1 s + 等待 11.6 s）为起点，逐项叠加。数值是估算上限，彼此有交叠，必须用 `TestModelPerfRealistic` 前后对照确认：

| 完成到 | 冷 `workouts` 估计 | 依据 |
| --- | --- | --- |
| 现状 | 31.7 s | 实测 |
| P1 | ≈26 s | 去掉 `addSource` 3.6 s、第二次 Hash 与 HR 信号 1.4 s、重复信号与校验序列化约 0.7 s |
| P1 + P2 | ≈15–18 s | 往返从约 1500 次降到十几次；不再两次 detoast/传输整包载荷，不再重解析 v6 stream。等待时间里多少属于这两项，要等批次 1 的细分数据 |
| P1 + P2 + P3a/b | ≈7–10 s | 再去掉 Normalize 深拷贝约 3.9 s、逐元素去重约 2 s、首次 Hash 与 refs 摘要的大部分约 1.5 s；分配预计从约 17 GB 降到 3 GB 以下 |
| + P4（4 并发） | ≈4–6 s | 只并行纯计算部分，数据库加载仍串行 |

**P0 的收益要单独看**：它不改变一次冷算的耗时，而是让“非特征模型发布 + 365 天回填”这种最常见的场景完全不发生冷算（`workouts` 维持在 warm 的约 0.3 s）。按 CHANGELOG，最近一周有 8 次换栈，每次都付出完整的冷算成本，所以 P0 在实际运行中的收益最大。

内存方面，每次冷算的累计分配 17.3 GB 中，Normalize 占 5.1 GB、Compute 占 6.2 GB、Exposure 占 2.4 GB、`addSource` 占 1.8 GB，几乎都来自 JSON 中间缓冲。P1+P3 会同时显著降低 GC 压力。

---

## 6. 实施顺序与验收

| 批次 | 内容 | 必跑验证 |
| --- | --- | --- |
| 1 | 给 `stackWorkouts` 加细分阶段：`workouts_cache_read`、`workouts_load_sql`、`workouts_v6_source`、`workouts_normalize`、`workouts_compute`、`workouts_exposure`，以及命中/未命中计数（只记计数和毫秒，不记标识或健康值） | `TestModelPerfRealistic` 输出新阶段 |
| 2 | P0 特征缓存与模型栈解耦 | 新增真实隔离 PG18 集成测试；`scripts/local/test.sh gate` |
| 3 | P1 去重复计算 | `workoutfeatures` 黄金测试；`go test -race ./...` |
| 4 | P2 批量加载 / v6 来源表 | 受影响的 PG18 集成测试；`TestModelPerfRealistic` 前后对照 |
| 5 | P3a 字节等价 JSON 编码器 | 差分模糊测试；黄金测试 |
| 6 | P3b / P4，视 profile 决定 | 同上 |

通用门禁（依据 AGENTS.md）：受影响的 Go 测试；SQL/事务改动另跑真实隔离 PG18 集成测试；完成阶段跑 `scripts/local/test.sh gate`（race、vet、依赖边界）；日栈性能用 `-tags integration,modelperf` 的 `TestModelPerfRealistic`，同机同构建前后对照，测量结果与 race 门禁分开报告。字节等价项必须证明 `InputHash`、`FactManifestHash` 与产物字节不变；做不到的就按合同变化处理（提升版本、更新 manifest、CHANGELOG 记录）。

---

## 7. 本次验证与局限

| 检查 | 结果 | 说明 |
| --- | --- | --- |
| `TestModelPerfRealistic` + `-cpuprofile/-memprofile` | 通过，528 s | `scripts/test-postgres.sh` 新建的一次性 PG 18.6 集群（fsync/full_page_writes/synchronous_commit/data_checksums 均开启），结束后 `RAI_TEST_CLUSTER_REMOVED=1`；未接触日常库或生产库 |
| 本次实测 | warm P50 790 ms；cold P50 35 051 ms / P95 35 644 ms；cold `workouts` 31 684 ms，`publish` 1 975 ms，`load_vo2` 818 ms，`effect_session_readiness` 689 ms；cold 累计分配 19 157 MB | 开启 profiling 采样，略有开销；cold n=2，样本很小 |
| `BenchmarkFoundationStages/45m` | 通过 | 未与其他任务并行 |
| `workoutfeatures` 一次性探针基准 | 已运行并删除 | 与 profile 测试并行，绝对值偏高，只看比例 |

局限：

- profile 文件只留在会话临时目录，没有提交；数据库等待（≈11.6 s）没有拆分到单条 SQL。
- 夹具只有一种形态：v6 单来源、无 series 封存块、无暂停、无 enrichment。真实数据里 v3 observation、series chunk、多来源的比例不同，各项占比会变化，P2/P3 的收益需要在多种形态的夹具下复测。
- 没有修改代码，也没有验证任何优化的实际效果；§5 的数字都是估算。
- 没有运行 `gate`、全量集成、App 编译、模拟器或真机验收（本次没有代码改动）。
- 本文放在 `docs/`，与 `docs/MODEL_REVIEW.md` 同属审查交付物；按 AGENTS.md 的文档约定，是否保留或在实施后删除由维护者决定。
