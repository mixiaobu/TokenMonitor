# PHASE5-TOTALS-FILE — Basalt `--totals-file` 权威核实(需求③)

- **日期**:2026-12-29 · **作者**:totals-audit(Phase 5 专职调研代理)· **性质**:只读核实
- **对象版本**:Basalt 0.10.0 / Lapilli 0.17.0,引擎自报 commit `1c40dc310a`
- **方法**:① Lapilli 源码树 `C:\Users\mixiaobu\Desktop\ai\lapilli`(无 .git,以引擎自报 commit 对齐);② 活引擎 `http://127.0.0.1:9091` 只读取证(GET /metrics,未重启/未 reset);③ 二进制交叉验证(`basalt.exe serve --help`,新进程、不碰活引擎);④ TokenMonitor Go 源码 + 模拟计数器测试。
- **配套交付**:`internal/collector/basalt/totalsfile_sim_test.go`(TestTotalsFile* 三个测试,全部 PASS)。
- **结论速览**:`--totals-file` 真实存在(flags.toml:675-677 + 二进制 help 逐字一致);默认值 `""`=未指定;持久化路径只能经 `--totals-file` 显式给出或经 `--config` 派生(totals.py:21-30);当前部署两者皆无 → 不持久化、重启归零(活引擎 since==started 实锤)。「默认开启」与「当前未启用」是机制层 vs 配置层两个层面,不矛盾(§任务 B)。TokenMonitor **无需改代码**:实例 ID 必变(started 段)→ 通道 A 对新实例走 first_observation 沿用连续基线 → **不重复累计**(模拟测试实证:累计 150 而非 250)。建议 bat 增加 `--totals-file`(供用户决策,本文档不改 bat)。

---

## 任务 A:14 问逐答

### Q1 参数 `--totals-file` 是否真实存在?

**存在。** 双重证据:

1. **flags.toml 定义**(`lapilli/data/flags.toml:675-677`,本次会话重读原文):
   - `:675` `totals-file.flag = {value = "PATH", default = ""}`
   - `:676` help 原文:`"file for persistent token counts (default: <config>.totals.json next to the config, and with several models <config>.totals.<model>.json, the name lowercased with spaces dropped; 'none' or 'off' disables)"`
   - `:677` doc:`"File that keeps the request and token counts across restarts. \`none\` or \`off\`: not kept. With no config file and no \`totals-file\`, the counts are not kept either."`
2. **二进制 help 输出**(`.\bin\basalt.exe serve --help`,exit 0,共 458 行,2026-12-29 12:08 采集):
   - L47 usage 行含 `[--totals-file PATH]`;
   - L341-343:`--totals-file PATH    file for persistent token counts (default: <config>.totals.json next to the config, and with several models <config>.totals.<model>.json, the name …` —— 与 flags.toml:676 **逐字一致**(仅换行差异)→ 发布的二进制与源码树版本一致。

配套 flag:`--totals-reset`(flags.toml:681-683;二进制 help L353):启动时把当前 totals 文件移为 `.prev.json` 再全新开始。

### Q2 默认参数值是什么?

**`""`(空字符串)**(flags.toml:675 `default = ""`)。空串在 Python 中为 falsy → `totals_path_of` 的 `if given:` 分支不进入(totals.py:26)→ 语义=「未指定」,而非「某个默认路径」。即:**默认值本身不含任何路径信息**;默认路径只在有 `--config` 时才派生出来(见 Q3)。

### Q3 默认是否存在持久化目标路径?

**不存在——除非提供 `--config` 或 `--totals-file`。** `totals_path_of` 完整解析逻辑(`lapilli/serve/totals.py:21-30`,原文):

```python
def totals_path_of(given: str, config: str | None) -> str | None:
    """Where the lifetime counters live: --totals-file, else '<config>.totals.json' next to the config.
    'none' or 'off' disables persistence. No config and no --totals-file: nowhere to keep them."""
    if given and given.lower() in ("none", "off"):      # :24-25 分支①:显式关闭
        return None
    if given:                                           # :26-27 分支②:显式给出 → 原样使用
        return given
    if not config:                                      # :28-29 分支③:两者皆无 → 无路径 ← 当前部署落此
        return None
    return str(Path(config).with_suffix("")) + ".totals.json"  # :30 分支④:经 config 派生
```

调用点:`server.py:1223` `tp = totals_path_of(a.totals_file, a.config)`。

### Q4 未传参数时实际行为?(当前部署)

**不持久化,重启归零。** 证据链(全部本次会话重读核实):

1. bat 全文无 `--totals-file`/`--config`(Q6)→ `totals_path_of("", None)` 走分支③(totals.py:28-29)返回 **None**。
2. `server.py:1239` `if tp:` 为假 → `s.totals_path` 保持构造默认 **None**(`service_core.py:449` `self.totals_path = None  # persistent counters file (None: this start only)`)。
3. 启动恢复:`load_totals` 提前返回(`service_core.py:488-489` `if not self.totals_path: return`)。
4. 运行期写盘:`_save_totals` 提前返回(`service_core.py:516-517` `if not self.totals_path or self._totals_broken: return`)。
5. **活引擎实锤**(GET /metrics,2026-12-29 12:04 采集):`totals.since == started == 1798449542`(since 即进程启动时刻——`service_core.py:456-457` `started_at = time.time(); totals_since = self.started_at`;无文件时 load_totals 不回拨)→ 有文件时 since 会早于 started(totals.py:72-74 回拨),两者相等正说明从未恢复过。
6. 全盘取证:`C:\Users\mixiaobu\Desktop\ai` 递归搜索 `*.totals.json` **零命中**(2026-12-29 11:53,pwsh Get-ChildItem -Recurse)。

→ 引擎重启后 requests_done/prompt/reused/written/prompt_ms/decode_ms 全部归零(`service_core.py:445-446` 初始零值 + 无恢复)。

### Q5 是否支持环境变量?

**不支持(源码树内无任何 env 通道)。** 依据:

- `totals_path_of(given, config)` 只接收 CLI 两参(totals.py:21);`given`=a.totals_file、`config`=a.config,均来自 flags 解析。
- 全 `serve/*.py` grep `os.environ|getenv`:13 处命中全部与 CUDA/HF 端点/控制台颜色/子进程环境有关(images.py:699、engine/process.py:330,487、models_install.py:52,141,515、vision.py:922、service_prompt.py:353,375、voice_companions.py:53、util/console.py:56,61、util/telemetry.py:36),**无一处涉及 totals**。
- flags.toml 的 flag 定义无 env 字段机制(:675 仅 `value`/`default`)。

**未证实边界**:basalt.exe 为编译产物,flag 解析层(Python→exe)源码树不可见;但 exe --help 输出与 flags.toml 逐字一致(Q1),且 serve/ 层零 env 逻辑,可合理排除 env 回退。

### Q6 是否由启动脚本自动注入?

**否。** `lapilli/start-qwen4-35b-a3b-fp4.bat` 全文 36 行(本次会话重读,:10-34 为命令体):

- 位置参数:模型文件 `Qwen4-35B-A3B-UD-Q8_K_XL-DQ8.basalt`(:10);
- 全部 flag(:11-34):`--gpu 0 --host 0.0.0.0 --port 9091 --max-context 1048576 --max-running 3 --kv int8 --kv-resident 32768 --ple-io ram --vram-reserve-mib 200 --ram-reserve-mib 16384 --prefill auto:32768 --prompt-cache 32 --prompt-cache-every 8192 --conversation-cache-mib 98304 --conversation-cache-slots 64 --conversation-cache-min-free-mib 32768 --conversation-cache-min-tokens 8192 --conversation-cache-prefault-mib 2048 --drafter dflash2 --spec 8 --vision cpu --reasoning-budget-tokens 6144 --thinking-loop-tokens 16 --thinking-max-codeblocks 6`;
- **无 `--totals-file`、无 `--config`、无 `--totals-reset`、无任何 `--cost-*`**。

### Q7 保存文件的实际路径规则?

- **单模型**:`tp` 原样使用(`server.py:1223` 解析 → `:1230` 返回;无 `several` 时不做派生)。
- **多模型**(`several`):每模型独立文件——`server.py:1224-1225` `if tp and several: tp = totals_path_for_model(tp, s.model)`;规则(`totals.py:33-39`):slug = 模型名小写、仅保留 ASCII 字母/数字/点(`"".join(c for c in model.lower() if c.isascii() and (c.isalnum() or c == "."))`,:36),路径 = `<原路径去后缀>.<slug>.json`(:39);docstring 例:`'Qwen 3.8 FN' -> '<config>.totals.qwen3.8fn.json'`(:34-35)。
- **冲突检测**:两模型 slug 相同 → `ModelError("models … would share the totals file …; rename one of them")`(`server.py:1226-1229`);slug 去点后为空 → ValueError(`totals.py:37-38`)。
- **pool(同模型多副本)**:每模型仍只有一个文件——副本共享主副本记账(`service.py:38-47` `share_model_state`:`self.accounting = primary`,:42),见 Q13。
- 路径赋值点唯一:`server.py:1244` `s.totals_path = tp`(构造默认 None,`service_core.py:449`)。

### Q8 写入触发时机?

**每请求完成即原子写盘。** 触发点(`service_finish.py:104-109`,本次会话重读原文):

```python
account = self.accounting                    # :104(pool 副本记到主副本)
account.requests_done += 1                   # :105
for key, add in (("prompt", seen), ("reused", …), ("written", n),
                 ("prompt_ms", …), ("decode_ms", …)):   # :106-107
    account.totals[key] += add               # :108
account._save_totals()                       # :109
```

`_save_totals`(`service_core.py:514-531`):快照 `{"since": int(self.totals_since), "requests": self.requests_done, **self.totals}`(:520)+ 成本字段(:521-526)→ `totals_write_file`(`totals.py:78-99`):同目录 `tempfile.mkstemp`(:89)→ `json.dump(indent=2)`(:92)→ **`os.replace(tmp, path)` 原子替换**(:93);异常时 unlink 临时文件并重抛(:94-99)→ 原文件永不半写。

另有两处写触发:`handler.py:1184`(成本字段经设置端点修改后)、`handler.py:1222`(`/api/totals-reset` 清零后立即写)。

### Q9 写入周期?

**每请求完成即写,非定时。** 全 `serve/*.py` grep `_save_totals(` 调用点仅 3 处(service_finish.py:109、handler.py:1184、handler.py:1222),无任何定时器/atexit 挂钩。写盘频率 = 请求完成频率;两次完成之间文件即最新状态 → 关闭/崩溃无丢失窗口(请求完成才进 totals,`service_finish.py:105-108`)。

### Q10 引擎正常关闭行为?

**无专门落盘、无清理。** 依据:

- 无 atexit/shutdown/signal 钩子调用 `_save_totals`(grep `_save_totals(` 全量仅 Q9 三处)——**无需**专门落盘:每请求完成已写,文件恒最新。
- 文件**保留**(不删除、不归档),下次启动 `load_totals` 恢复(`server.py:1245`)。
- 唯一「清理」语义是启动时的 `--totals-reset`:`totals_reset_file`(`totals.py:102-110`)把当前文件 `path.replace(.prev.json)` 后返回旧路径(`server.py:1240-1243` 调用并打印)。
- 活引擎未启用持久化(Q4)→ 当前部署关闭即全部丢失(仅 TokenMonitor 的 request_log 留有明细)。

### Q11 引擎异常退出行为?

两层:

1. **进程异常退出(崩溃/kill/断电)**:不丢已完成的计数——文件在每次请求完成时已原子替换(Q8/Q9);在途请求尚未计入 totals(完成才计),语义自洽。原文件永不半写(os.replace 原子性,`totals.py:93`)。
2. **写盘错误(OSError)**:类级 latch 静默降级——`service_core.py:528-531`:

```python
except OSError as e:
    if not self._totals_broken:
        self._totals_broken = True
        print(f"[server] warning: could not write totals to {self.totals_path}: {e}", flush=True)
```

`_totals_broken = False` 是**类属性**(`service_core.py:482`)→ 全部 Service 实例共享:任一服务写盘失败一次 → 打印一次警告 → **整个进程此后不再尝试写盘,直到重启**。读侧容错:`totals_load_file`(`totals.py:42-52`)文件缺失/JSON 损坏/顶层非 dict → 返回 `{}` → 按首次启动处理,绝不报错阻塞启动。

### Q12 重启是否恢复累计计数器?

**有文件 → 加性恢复 + since 回拨;无文件 → 全归零。**

- **有文件**:`load_totals`(`service_core.py:484-512`)→ `totals_load_file`(:491)→ `totals_add_saved`(`totals.py:64-75`):六键(`TOTALS_KEYS = ("requests","prompt","reused","written","prompt_ms","decode_ms")`,:18)中**有限数值加性合并**(:68-71,`totals[key] = totals.get(key, 0) + v`);`since` 仅在存档值更小时**回拨**(:72-74,使打印窗口覆盖文件记住的所有启动);`requests_done` 恢复(`service_core.py:499-500` `if "requests" in merged: self.requests_done = merged["requests"]`);成本字段仅当 CLI 未显式给出时才从文件恢复(:502-512)。
- **无文件**(当前部署):`load_totals` 提前返回(:488-489)→ `requests_done=0`(:445)、totals 五键零(:446)、`totals_since=started_at=time.time()`(:456-457)→ **全归零**。
- **TokenMonitor 侧恢复语义**:实例 ID=`<since>-<commit>-<started>`(`metrics/engine.go:421-435`)。有文件重启:since 回拨旧值、started 必新 → **实例 ID 必变**(started 段)→ 通道 A 对新实例 first_observation(`storage/channela.go:187-209`)基线=恢复后的连续值 → **不重复累计、不加性重放**(模拟测试实证,任务 C)。无文件重启:totals 归零 + 实例 ID 变 → 同样 first_observation(基线=0),旧实例增量已落库不丢。

### Q13 是否跨模型共享?

**不共享——每模型独立文件;pool 副本共享主副本记账(天然不重不漏)。**

- 多模型:每模型一个文件(Q7;`server.py:1224-1229`,冲突即 ModelError)。
- pool(同模型多副本):`share_model_state`(`service.py:38-47`)令副本 `self.accounting = primary`(:42),请求完成经 `account = self.accounting`(`service_finish.py:104`)记到**主副本**的 totals → 累计只发生一次,不存在「每副本各记一份再求和」。
- `/metrics` 聚合层:`router_status.metrics()`(`router_status.py:33-99`)对 pool 仅合并 live/slots/kv/preempted/tok_s/ram_experts(:41-70),**totals 段原样透传** `svc.metrics()`(:40;totals 构造点 `service_status.py:261` `{"since": int(account.totals_since), "requests": account.requests_done, **account.totals}`)——即 pool 的 /metrics totals = 主副本(=全 pool)totals,无需也不应再合计。
- TokenMonitor 侧:多模型时逐模型轮询求和(`docs/PHASE3.5-COUNTER-MATRIX.md:194` 既有结论,本次未重验该 Go 侧细节——标记未证实)。

### Q14 当前 TokenMonitor 的实例识别是否兼容?

**兼容,零代码改动。** 机制链(全部本次会话重读核实):

1. **实例 ID 构成**:`composeInstanceID` = `"<since>-<commit>-<started>"`(`metrics/engine.go:421-435`;访问器 `InstanceID()` :293-297)。started 段为 lead ruling 必选项:server 重启保留 since/commit 时,仅 started 段移动 → 新旧实例 ID 必不同,历史行不会被 REPLACE 覆盖。
2. **带 `--totals-file` 重启的引擎侧形状**:since 回拨旧值(`totals.py:72-74`)+ started 新(`service_core.py:456`)+ 计数从文件恢复(Q12)→ /metrics 呈现「since 旧、started 新、totals 连续」。
3. **TokenMonitor 三重重启检测**(`metrics/engine.go:104-150`):① `doc.Started` 变化 → `serverRestartSeen` latch(:113-126;首观测不触发,:115-121);② `gaps.engine_start` 仅记录(:128-133);③ `doc.Totals.Since` 变化 → `instanceChanged`(:136-143)。**带文件重启:started 变 → ①触发;since 未变 → ③不触发**(instanceChanged=false)。
4. **gap 记录**:`accounting.go:89-94` TakeServerRestart → 记 `engine_restart` gap——**有文件也记**(进程确实重启、宕机窗口不可观测,这是诚实 gap;「不记伪 gap」特指 counter_reset,见任务 C 的辨析)。
5. **通道 A 基线处理**:检查点按 instance_id 键控(`storage/channela.go:184` getCheckpointOn);新实例 → `sql.ErrNoRows` → **first_observation**(:187-209):基线=当前 totals(即文件恢复的连续值)、**零聚合** → 恢复值绝不再应用一遍。
6. **无跨实例基线搬运也无需搬运**:`polling.go:258-268` instanceChanged 只置 refreshDue/reqChanged/probeDue;`accounting.go:101-103` 实例变更只注册 engine_instances。first_observation 的「基线=当前值」天然沿用连续数值。
7. **防 clobber**:`writeCheckpointLocked` 仅在 ErrNoRows 时用零基线、其余错误跳过写(`accounting.go:204-219`,Phase 3.5 洞c 修复)→ 通道 A 基线不被通道 B 游标写覆盖。
8. **模拟测试实证**(任务 C):累计 150 而非 250;无 counter_reset 伪 gap。

---

## 任务 B:「默认开启」与「当前部署未启用」的关系

上阶段两个表述(`docs/PHASE4-ACCEPTANCE.md:61-62` 问题 L;`docs/PHASE3.5-FOLLOWUP.md:15,142-183` §四):

> 「引擎支持且**默认开启**(有 config 时,totals.py:21-39)」 vs 「**当前部署未启用**(启动 bat 未传 `--totals-file`,计数器仍随引擎重启归零)」

**两结论不矛盾——是「机制默认开」与「当前无路径配置」两个层面。** 用 `totals_path_of` 的完整四分支实锤(totals.py:21-30,Q3 已引原文):

| 分支 | 条件 | 返回 | 语义 |
|---|---|---|---|
| ① :24-25 | `given` ∈ {none, off}(不区分大小写) | `None` | 显式关闭持久化 |
| ② :26-27 | `given` 非空 | `given` | 显式路径,**无需 config 即生效** |
| ③ :28-29 | 无 given 且无 config | `None` | **两者皆无 → 无处可存 ← 当前部署落此** |
| ④ :30 | 无 given 但有 config | `<config 去后缀>.totals.json` | **机制「默认开启」的唯一体现:有 config 就自动派生路径,无需任何额外开关** |

- **「默认开启」指机制层面**:`load_totals`/`_save_totals` 只检查 `totals_path` 是否存在(`service_core.py:488,516`),没有任何独立的「totals 开关」。一旦路径存在(分支②显式给出,或分支④经 config 自动派生),持久化立即自动生效——写盘、恢复、since 回拨、加性合并全部就位。这就是「(有 config 时)默认开启」的准确含义:**有路径即开,无开关可关**(除了分支①的 none/off)。
- **「当前部署未启用」指配置层面**:bat 既无 `--totals-file` 也无 `--config`(Q6 全文核对)→ 走分支③ → `totals_path_of` 返回 None → `totals_path` 恒 None → 机制虽「默认开」但**没有落盘目标** → 实际不持久化。
- 默认值 `""`(flags.toml:675)是「未指定」而非「某默认路径」;唯一能自动产生路径的输入是 `--config`(分支④)。
- **一句话**:「默认开启」= 机制无开关、有路径即自动持久化;「未启用」= 当前部署没有任何路径来源(分支③)。前者描述引擎能力,后者描述部署事实,二者正交。
- **勘误确认**(`docs/audit-phase3-basalt.md:85`):「`requests_done` 永不持久化(service_core.py:445)」对当前源码**不真**——配置路径时 requests_done 既写盘(`service_core.py:520` 快照 `"requests": self.requests_done`)也恢复(`:499-500`);仅对**当前部署**(无路径)而言它确实不持久化。`docs/PHASE4-ACCEPTANCE.md:62` 的勘误表述成立。

---

## 任务 C:模拟计数器测试(核心交付)

### 交付物

`internal/collector/basalt/totalsfile_sim_test.go`(新增,package basalt;未改 A 的任何文件)。测试基建全部复用既有 helper:`newFakeEngine`/`SetMetrics`/`SetTotals`/`ResetTotals`(fakeengine_test.go)、`newTestDB`(→ `t.TempDir()`,不碰 %APPDATA%)、`newTestCollector`、`newClock`/`driveOnline`/`driveUntil`(harness_test.go)、`channelACheckpoint`/`channelADaily`/`gapsOfKind`(channela_test.go/accounting_test.go)。实例 ID 用 `tfInstanceID` 复刻 `composeInstanceID` 形状;文档用 `tfDoc` 完全控制 since/started/六计数器。

### 三个测试与断言

**1. `TestTotalsFileRestartContinuousNoDoubleCount`(任务场景 1+2)——PASS(0.18s)**

- 阶段 A:实例1(since=started=S1)首观测 → 断言检查点基线全零、daily_usage 全零(首观测不聚合)、engine_restart/counter_reset gap 均 0(首次见到 started 不是重启,engine.go:115-121)。
- 阶段 B:`SetTotals(200,1000,400,100)` → 断言 daily_usage={Requests:100, Input:1000, Output:200, Cached:400}(Δ 加性落库)、counter_reset=0、实例1 已注册。
- 阶段 C(**模拟带 `--totals-file` 重启**):新文档 since 仍=S1(回拨旧值,totals.py:72-74)、started=S2(新,service_core.py:456)、totals 恢复 100/1000/400/200、requests[] 清空 → 断言:
  - 实例2 检查点基线 = **(100,1000,400,200)——沿用的连续值,不是 0**(若是 0,下阶段会把整段 100 再应用一遍,即「250」形状);
  - daily_usage **仍是 100**(首观测不得把恢复值再应用一遍);
  - **counter_reset gap = 0**(数值连续 → 无伪 gap);
  - engine_restart gap **恰 1**(started S1→S2 为真,诚实 gap);
  - 实例1、实例2 注册行都在(实例变更被检测、历史不覆盖)。
- 阶段 D:增长到 150 → **决定性断言:daily_usage={150,1500,300,600}——累计 150,不是 250(不重复累计)**;counter_reset 仍 0。

**2. `TestTotalsFileNoArchiveRestartRebaseline`(任务场景 3 对照)——PASS(0.12s)**

- 实例1 累计到 150 后,**模拟无 `--totals-file` 重启的真实形状**:无文件 → load_totals 提前返回(service_core.py:488-490)→ totals_since 保持构造时的新启动时间(:456-457)→ **since==started==新值、六计数器全零**。
- 断言:新实例首观测基线=0(**重基线**);daily_usage **仍是 150(实例1 已落库、不丢、不回减)**;**counter_reset=0**(真实重启移动 started → 实例 ID 变化 → 走 first_observation,不是 delta<0);engine_restart=1;实例3 已注册。
- 增长到 50 → daily_usage={200,2000,400,800}:**实例2 自身累计从 0 起(=50),台账=150+50=200**(不丢不重)。

**3. `TestTotalsFileSameInstanceRegressionGap`(delta<0 机制本身)——PASS(0.11s)**

- 实例1 累计到 150 后,同实例回退(`fe.ResetTotals(0,0,0)`:since/started 不变、计数归零;fakeengine_test.go:362-375,既有 TestAccountingCounterResetGap 同型)→ 断言:**counter_reset gap 恰 1**;daily_usage 仍 150(**聚合不回减**);基线重基到全 0;engine_restart=0(同实例);实例注册行保留。
- 回退后增长到 50 → daily_usage={200,…}(重基线后 Δ 照常加性应用)。

### 关键辨析:「delta<0→记 gap」预期 vs 真实引擎形状

任务书场景 3 预期「delta<0 → 记 gap、不回减、重基线」。源码核实结论:**该预期对「同实例回退」形状成立(测试 3 实证),但真实引擎的任何重启都不走这条路**:

- 任何 server 重启都移动 started 段(service_core.py:456)→ 实例 ID 必变 → 通道 A 对新实例走 **first_observation**(channela.go:187-209,ErrNoRows → 基线=当前 totals、零聚合)——「重基线、不回减、实例2 从 0 起」的效果完全相同,只是机制是 first_observation 而非 delta<0,且**不产生 counter_reset gap**(产生的是 engine_restart gap)。
- 甚至 `POST /api/totals-reset` 也把 `totals_since` 置为 `time.time()`(`handler.py:1221`)→ since 段移动 → 实例 ID 同样变化 → 真实引擎上该端点也走 first_observation。fake 的 `ResetTotals`(since 保持)建模的是「保留式复位」形状。
- 因此 `storage/channela.go:259-272` 的 delta<0/counter_reset 是**防御性路径**:兜底「since+commit+started 全不变而 totals 回退」的一切残余形状(手改文件后重载、未来引擎版本、保留式复位)。`metrics/engine.go:319-322` 的 TakeCountersReset 注释列举的三种形状中,前两种(无存档重启、/api/totals-reset)在通道 A 视角其实都换了实例 ID。
- 既有测试 `TestAccountingCounterResetGap`(accounting_test.go:290-319)用 fake ResetTotals 形状验证同一机制,与本测试 3 一致。

### 测试命令与结果

```
$env:Path = "D:\go\bin;C:\Users\mixiaobu\go\bin;" + $env:Path
go vet ./internal/collector/basalt/                                  → exit 0
go test ./internal/collector/basalt/ -run TestTotalsFile -count=1 -v
  → TestTotalsFileRestartContinuousNoDoubleCount   PASS (0.18s)
  → TestTotalsFileNoArchiveRestartRebaseline       PASS (0.12s)
  → TestTotalsFileSameInstanceRegressionGap        PASS (0.11s)
  → ok tokenmonitor/internal/collector/basalt 0.601s   exit 0
go test ./internal/collector/basalt/ -count=1                          → ok 19.445s  exit 0(A 的既有测试全部不破坏)
go build ./...                                                        → exit 0
```

(2026-12-29 12:00-12:01 采集;工作目录 `C:\Users\mixiaobu\Desktop\ai\LlamaMonitor\TokenMonitor`。)

### 结论与应用 bug

- **证实:启用 `--totals-file` 后,TokenMonitor 不会重复累计。** 实例 ID 变化(started 段)使通道 A 对新实例 first_observation、基线=文件恢复的连续值;旧实例增量已按 Δ 落库;新实例只落自己产生的 Δ。累计值 = 真实请求总量(测试实证 150,而非重复累计的 250)。
- **发现的应用 bug:无。** 一处表述性观察(非 bug):`docs/PHASE3.5-COUNTER-MATRIX.md:188` #5 建议中「TokenMonitor 侧无需改代码,实例 ID 逻辑已兼容 since 回拨」——结论正确(本次测试实证),但机理表述可更精确:兼容的关键不是「since 回拨」本身(since 回拨反而不触发 instanceChanged),而是「started 段必新 → 实例 ID 必变 → first_observation 沿用当前值」。建议 Phase 5 验收文档采用本文档 Q14 的表述。

---

## 当前部署实况(证据汇总)

1. **bat 全文无 `--totals-file`/`--config`**:`start-qwen4-35b-a3b-fp4.bat:10-34`(Q6 全量列出 24 个 flag + 位置参数)。
2. **活引擎 /metrics**(只读 GET,2026-12-29 12:04):`started=1798449542`、`totals.since=1798449542`(**相等**=从未恢复过存档,Q4-5)、`requests=3503`、`prompt=306492526`、`reused=289490599`、`written=5110802`、`engine.commit=1c40dc310a`、`engine.version=0.10.0`、`lapilli=0.17.0`。
3. **全盘无 `*.totals.json`**:`C:\Users\mixiaobu\Desktop\ai` 递归搜索零命中(2026-12-29 11:53)。
4. **二进制与源码树一致**:`basalt.exe serve --help` L341-343/L353 与 flags.toml:676/682 逐字一致(Q1)。

→ **当前部署:totals 持久化机制存在且「默认开」,但无落盘目标 → 引擎重启即全归零;TokenMonitor 的 request_log(monitor.db)是唯一持久明细账本。**

---

## 与既有文档的关系

| 文档 | 关系 |
|---|---|
| `docs/audit-phase3-basalt.md:85` | **勘误确认**:「requests_done 永不持久化」对当前源码不真(有路径时写盘 :520 + 恢复 :499-500);仅当前部署(无路径)为真。:35/:311/:333/:632/:646 的「当前部署无存档」结论全部再核实成立。 |
| `docs/PHASE3.5-FOLLOWUP.md` §四(:142-183) | 全部结论再核实成立;本文档 §任务 A 为其权威扩充版(14 问逐答 + 二进制交叉验证)。:183 的 bat 增补示例见下文建议。 |
| `docs/PHASE4-ACCEPTANCE.md:61-62` 问题 L | 两结论矛盾由本文档 §任务 B 消解(机制层 vs 配置层);勘误表述成立。 |
| `docs/PHASE3.5-COUNTER-MATRIX.md:188` #5 | 结论成立且升级为「模拟测试实证」;机理表述建议按本文档 Q14 修正(started 段而非 since 回拨)。 |
| `docs/PHASE3-ACCOUNTING-FREEZE.md:52` §2-8 | 「totals 保留是有条件的」成立;本文档 Q12/Q14 为其 Go 侧实证。 |
| `docs/PHASE5-PLAN.md:27` 需求③ / :89 问题 J | 由本文档回答完毕。 |

---

## 建议(供用户决策;本次未改 bat)

**建议:给启动 bat 增加 `--totals-file`。** 理由与注意点:

- **加法**(示例,沿用 PHASE3.5-FOLLOWUP.md:183 的路径风格):
  ```
  --totals-file "C:\Users\mixiaobu\Desktop\ai\lapilli\qwen4-35b-a3b.totals.json" ^
  ```
  无需 `--config` 即生效(totals.py:26-27 分支②先于 config 分支)。
- **收益**:① 引擎侧六计数器 + requests_done 跨重启连续(requests_done 首次获得持久化);② TokenMonitor 通道 A 的「引擎重启断档面」从「totals 归零」收窄为「totals 连续」——实例 ID 仍变(started 段)、engine_restart gap 仍记(宕机窗口仍不可观测),但累计值不再断;③ **TokenMonitor 零代码改动**(任务 C 测试实证)。
- **成本**:每请求完成一次原子写盘(tempfile + os.replace,几百字节 JSON;totals.py:89-93),可忽略。
- **注意**:① `_totals_broken` 是类级 latch——任一写盘 OSError 后整个进程停止写盘直到重启(service_core.py:482,528-531),磁盘满等场景需人工介入;② 文件被手删/改小 → 加性合并 + since 回拨(totals.py:64-75),TokenMonitor 侧安全(first_observation 沿用当前值);③ 将来加第二个模型(several)→ 自动派生 per-model 子路径(server.py:1224-1225),slug 冲突会启动报错;④ 想清零历史用启动参数 `--totals-reset`(文件移 `.prev.json`,server.py:1240-1243)或运行期 `POST /api/totals-reset`(handler.py:1211-1224,注意它同时把 since 置为当前时刻,:1221)。
- **红线遵守**:本文档与测试未改 bat、未改 lapilli、未重启活引擎、未调 /api/totals-reset、未碰 %APPDATA%。

---

## 未证实清单(不臆断)

1. **basalt.exe 内部 flag 解析层**:编译产物,源码树不可见;仅以 exe --help 与 flags.toml 逐字一致作版本对齐佐证(Q1/Q5)。
2. **`_totals_broken` 触发后的实际行为**:类级 latch 为源码阅读结论,未做故障注入(红线:不扰动活引擎)。
3. **启用 `--totals-file` 后真实重启的恢复行为**:未重启活引擎验证;由源码(totals.py/service_core.py)+ 模拟测试(任务 C)双重支撑。
4. **TokenMonitor 多模型逐模型轮询求和的 Go 侧细节**(COUNTER-MATRIX:194 结论):本次未重验。
5. **pool 多副本 + 多模型同时启用时 totals 文件与 accounting 的交互**:读了 share_model_state/router_status 代码,未实测。
