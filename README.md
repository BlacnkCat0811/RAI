# RAI

个人自用的 iOS 跑步 App：HealthKit → 服务端（Go + PostgreSQL）→ 分析与训练建议 → App 展示。

底部为「首页 / 运动 / 训练 / 统计 / 我的」。首页以图表为主：今日训练、准备度/恢复/跑力/高强度恢复四宫格、训练负荷与负荷构成、带轨迹的最近运动；统计按周、月、年查看距离、时间、负荷、个人配速五区和平均心率；
运动模型（准备度、跑力、训练负荷、恢复）从首页与统计进入。数据不足时留空，不补成 0。

标签页与详情页都使用插画背景（详情页按主题共用雪原、黄昏、草原、林荫四张），统一使用圆体标题、石墨色文字和蓝紫数据图表。iOS 26 的导航控件、卡片和操作按钮使用液态玻璃，表单使用半透明分组。开启「降低透明度」后使用实色表面。

- 现在怎么工作：[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)
- 接口：[docs/API.md](docs/API.md)
- 每次上线了什么：[CHANGELOG.md](CHANGELOG.md)
- 工程约定：[AGENTS.md](AGENTS.md)
- 原始设计方案（保留原文）：[RAI-Go-PostgreSQL架构重设计与实施方案.md](RAI-Go-PostgreSQL架构重设计与实施方案.md)；
  各专题方案为根目录 `RAI-*.md`；历史资料在 `docs/archive/`、`scripts/archive/`（只读）

模型的公式参数都是设计值，未经真实数据系统校准。下文说的“校准”指用确认的测试或比赛确定个人参数（如阈值配速 vT、长距离形状 bL），不是校准模型本身。

## 本机跑起来

首次准备工具链（Go、PostgreSQL 18 都装在 `.local/` 下，不需要 sudo）：

```bash
scripts/local/bootstrap.sh
```

日常检查：

```bash
scripts/local/test.sh quick          # Go 单测 + vet + 依赖边界
scripts/local/test.sh swift          # iOS 包单测（SyncCore / ProductCore）
scripts/local/test.sh simulator      # App 模拟器回归
scripts/local/test.sh training-ui    # 自适应计划 UI → 本机 API/Worker → 一次性 PG18
scripts/local/test.sh integration    # 隔离 PG18 集成测试（改 SQL/事务时跑）
scripts/local/test.sh gate           # 完成门禁：race + vet + 边界 + admin 迁移
scripts/local/test.sh full           # 全量：uncached race、sqlc diff、全量隔离 PG18 回归
```

本机起一个后端供手机／模拟器联调：`scripts/local/stack.sh`（见脚本头部说明）。

## 真机验收

设置写在 `.local/device.json`（不入库；样例 [scripts/local/device.example.json](scripts/local/device.example.json)），
可用键：`run`（独立状态目录）、`pgPort`、`httpPort`、`host`、`derived`、`configuration`。临时改某一项时，
对应的 `RAI_LOCAL_DEVICE_*` 环境变量仍可覆盖。连上 USB iPhone 后直接运行：

```bash
python3 scripts/local/device.py install
python3 scripts/local/device.py probe    # 仅验证 iPhone → Mac 与数据集身份
python3 scripts/local/device.py daily    # 只读 HealthKit，一次有时间预算的日常健康同步
python3 scripts/local/device.py report   # 只输出状态、锚点/待办计数和版本计数
python3 scripts/local/device.py training # 打开训练页面，使用独立命令日志和缓存
```

`training` 不请求 HealthKit 授权，也不读正常会话凭证；真实原始载荷只保存在受保护的手机状态和本机 PG 中。
同步轮次结束不代表回溯已完整，待办会留到下轮继续。只读结构诊断：`python3 scripts/local/device.py structure --workout <uuid>`
（只输出点数、采样间隔与时间戳摘要，不导出心率值）。没有手机时用 `scripts/local/test.sh training-ui`，但模拟器不替代真机验收。

## 把手机连上服务器

打开 App「我的 → 服务器与健康授权」，填写服务器地址和固定令牌即可连接（设备标识在握手时自动从服务端获取）。
服务端用 `RAI_DEVICE_TOKEN_FILE`（或 `RAI_DEVICE_TOKEN`）配置固定令牌（43–249 个字符、无空白，例如 `openssl rand -base64 48 | tr -d '\n/+='`）；
它始终对应当前未停用的数据集的采集设备，换库、新建数据集或恢复后令牌不变，App 会自动跟随新的设备标识，无需重新连接。
空库仍需先运行一次 `rai init` 建立数据集；`rai init` / `new-dataset` 生成的随机令牌照常可用。


- 在「手动填写」填入 `https://域名?token=你的令牌`（或分别填服务器地址和访问令牌）；
- 也可以复制后在页面点「粘贴连接地址」。

若服务器用 `rai init`（或 `rai admin new-dataset`）生成了凭证文件，也可在电脑上运行：

```bash
python3 scripts/connect-link.py /绝对路径/凭证文件.json        # 生成 rai://connect?...
python3 scripts/connect-link.py --url /绝对路径/凭证文件.json  # 生成 https://...?token=...
```

把输出的 `rai://connect?…` 链接用 AirDrop / 备忘录发到 iPhone 并点开确认，或直接粘贴到 App 里。
链接里含设备令牌，用完即删，不要贴到聊天或工单里。
首次打开 App 时首页的「开始使用」卡片会依次引导：连接服务器 → 授权读取健康数据 → 填写最大心率。

连接后，新的跑步在跑完约 1 分钟后自动上传（约 30 分钟后再补传一次晚到的数据）；更早的历史在
「我的 → 跑步记录同步」点「补传历史记录」。

## 跑力参数回测

离线检查跑力参数是否适合自己的数据，不改生产。导出文件含个人健康衍生特征，只放本机 `.local/`（已 gitignore），不提交、不上传。

```bash
rai analysis export-run-fitness --dataset <数据集ID> --from 2025-11-01 --through 2026-11-17 --out run-fitness-export.json   # 在能连库的地方运行，再把文件拷到本机 .local/backtest/
```

```bash
cd apps/server && go run ./cmd/rai-backtest -in ../../.local/backtest/run-fitness-export.json
```

导出与其他 `rai analysis` 命令一样用 `RAI_DATABASE_URL` 连库，只读一个快照、不写库。回测默认只出现行策略的基线；
`-sweep beta|tau|window|share|time` 或 `-candidates 文件`（`[{"name":"…","policy":{"beta":1.1}}]`）做走前比较，
`-json` 输出完整报告。选优看扣偏后的按次 MAE（`test cWMAE`），原始 MAE 只作参考：只平移分数刻度的候选会让原始 MAE 看起来大幅改善。

其他手表（Garmin、COROS 等）的历史跑步可从 FIT 文件转换后同样回测（多来源时加 `-source all`）：

```bash
cd apps/server && go run ./cmd/rai-fit-export -out ../../.local/backtest/fit-export.json -reference ../../.local/backtest/run-fitness-export.json <FIT 导出目录>...
cd apps/server && go run ./cmd/rai-backtest -in ../../.local/backtest/fit-export.json -source all -sweep time
```

`-reference` 沿用云端导出的心率参考与时区，也可用 `-max-hr`、`-rest-hr`、`-timezone` 显式给出。FIT 不带环境天气，按缺天气计权。

**当前结论（2026-11-22）**：用约 300 次 Garmin／COROS 历史跑步（2023–2026）和云端约 45 次 Apple Watch 跑步复核：

- 单次分原先取决于跑多久：同一次长跑只取前 15 分钟计分会高约 5 分（两套设备一致），因为前 10–15 分钟心率还没跟上配速。
  策略 1.4 起默认按跑动时间校正（前段动力学 + 缓慢漂移，形状由跑内固定效应拟合，用另一套设备样本外验证），跑长偏差降到 ±1 分以内，
  平均水平基本不变。这是结构性修正，依据是跑内截断检验，不是心率 MAE（各时间模型在公平回测下心率误差只差 ±2%）。
- 旧回测把一个共用的线性漂移项加在所有候选上，又按原始 MAE 选优，使旧线性漂移校正显得降低误差 10–25%，其实主要是常数偏差；
  现在每个候选用自己的时间模型预测，并按扣偏后误差选优。
- β：1.05–1.2 在公平回测下只把心率误差降 1–4%，却让单次分波动增加 15–30%，并降低与 Garmin VO₂max 走势的一致性，保持 1.0。
  τ、窗口、单日占比上限、净坡度模式都没有稳定收益。最大心率设定与历年实测峰值吻合。
- 半马检验（2026-11-23）：5 场官方半马（官方距离与净成绩，其中 3 场只有成绩与逐秒心率记录、2 场来自旧 Apple Watch），赛前状态由同期
  Garmin／COROS 逐秒数据给出。每场单独评估（只用训练证据）时，预测平均偏差约 0、平均绝对误差约 1.6%（关闭跑动时间校正为 2.0%），
  阈值强度先验 rT=0.88 会整体偏快约 3.4%，所以 rT 保持 0.85，绝对水平没有系统偏差。问题在比赛证据：旧策略下前一场比赛会把
  4–11 周后、成绩已经明显提升的下一场钉在旧水平（偏慢 3–9%）。策略 1.5 把比赛证据衰减时间常数由 42 天缩短到 28 天、比赛观测
  σ 由 0.03 放宽到 0.05，按顺序评估的平均绝对误差由约 4.0% 降到约 2.4%，心率回测不变。旧手表 2024–2025 年的跑步在 Apple 健康
  导出里只剩汇总样本，不能当心率证据。官方成绩可用 `rai-backtest -races 文件` 直接加入回测（格式见 `docs/ARCHITECTURE.md`）。

**积累可用数据**

1. 固定用一块手表跑。日栈只用最新来源，换表或混戴会把样本拆散。
2. 每次跑步留一段平稳跑：平路、10–20 分钟以上配速稳定不停顿，心率不明显漂移（≤2 bpm/分钟）、坡度 ≤5%。
   没有合格稳态片段的跑步不产生心率回测目标。
3. 每 6–8 周在 App“跑力 → 跑步能力测试”做一次 30 分钟全力计时跑：可发送到 Apple Watch 按步骤引导，配速建议由服务端给出；
   同步后 App 可按手表计划识别，或在预定日的新户外跑里找候选，随后预填主段供确认。室外平路、中间不停、5–25℃。它校准阈值配速 vT 与乳酸阈值心率。
   “25 分钟阈值稳定跑”标注不当作全力成绩，目前只作普通稳态证据，不校准任何参数。
   长距离形状 bL（半马／全马预测）只能由超过 40 分钟的确认比赛校准，例如半马比赛。
4. 出现“建议复核最大心率”时更新最大心率；设定错误是跑力最大的单一误差源。
5. 每月导出一次并跑 `-sweep beta`，观察结论是否稳定。

**何时考虑改 `DefaultPolicy`**（新 ConfigHash、新模型栈，部署后回填修订历史）：同一来源 ≥40 次带稳态片段的跑步、
各切分日都选中同一候选、测试段扣偏后按次心率 MAE 比现行策略低 10% 以上，三条同时满足；或者像跑动时间校正那样，
同次跑步内的检验（跑长偏差、跑内去趋势标准差）在两套设备上都确认了结构性偏差，且心率误差不变差。

## 部署

发布模板在 `deploy/release/`（compose：postgres + api + worker + model-activate + admin；运维快照 `monitor` 需 `--profile tools`），本机／NAS 自部署见
`deploy/local/README.md`。API 与 Worker 同一镜像；API 不自动迁移、不自动创建数据集。部署后在 CHANGELOG 加一行。

模型在部署后自动激活：一次性服务 `model-activate`（owner 角色）在 Worker 健康后运行
`rai analysis model-stack auto-activate`，登记镜像内置的模型栈，等当天结果和近 365 天历史回填完成后切换（保留 previous）；
已是该栈时什么都不做。默认最多等 2 小时，可再次运行，进度保留。超时、计算或回填失败
（`history_backfill_paused`，用 `rai analysis backfill resume` 重试）、或检测到旧镜像回部署时退出码非零，旧栈继续生效。
部署命令只启动了指定服务（如 `up -d --wait api worker`）时，再执行一次 `docker compose run --rm model-activate`。
回滚仍需手动 `rollback-real`。约束见 [模型发布兼容性](docs/ARCHITECTURE.md#模型发布兼容性)。
