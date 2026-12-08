# AX 原始状态与回调阶段核验（2026-12-08）

本批修复的是 RF 库中 AX 未设置状态的丢失，以及 Join、主链路建立、重连、型号重置和配置恢复之间的阶段差异。源码修改和验证均在离线环境进行，没有部署、重启、切换或写入现网。

原厂完整 RF 记录的 `0x32..0x39` 依次为下行/上行 MU-MIMO、下行/上行 OFDMA、TWT、GI、6 GHz、PSC。`255` 是未设置状态，不能提前当成 false。Go 增加独立的 `native_ax_state` 八字节状态，布尔字段只是 `raw==1` 的视图，发送时另按控制能力过滤。

## 入口与阶段

| 入口 | 原厂行为 | Go 对齐 |
| --- | --- | --- |
| RF SQLite 恢复 | 七个开关的文本 `null` 恢复为255；SQL NULL 失败；GI 按有符号数字恢复 | 保留原始字节，移除按 mode 推测 MU 的替代规则 |
| Join listener `612038 → 620c9c` | 结果码成功、实际 b2 存在、main70 和型号查询通过后，使用 radio1 型号位为各射频补仍为255的字段 | 当前 Join 的 b2 单独进入 APStatus；按 AP 落盘，不改共享模板，也不从缓存 AXDefaults 重放 |
| Master `616a80 → 620a4c` | 独立于 main70；未设 MU 取1，OFDMA/TWT 取0；不补 GI/6G/PSC；checksum 同异都执行 | OnMaster 在 Mesh 阶段后执行；失败后在 RF 生产前按当前 epoch 重试；保存改变后丢弃旧配置快照 |
| Common/model reset `619f34` | 八个 AX 字节先置255，之后才由相应回调解析 | modelResetRadio 保留未设态；完整型号能力下缺少高级 RF 记录时也先建立未设态 |
| 重连与重复回调 | 已为0/1或其他非255的字段不再取 AP 默认值 | 解析后的值持久保留；重复 master 不制造配置版本或静态下发循环 |
| SQL 写回后重启/恢复 | 开关0写 off，255写 null，其他非零写 on；GI 以有符号数写回 | 普通保存保留当前运行态 raw2 等值，仅在程序启动读取和备份恢复边界转为1；处理全部配置继承位置 |
| 完整 RF 手动编辑 | 用户明确设置替代未设状态 | radio HTTP 入口和浏览器表单移除旧原始状态；单独改信道等标量继续保留它 |

合成 HDAP 配对库存通过 `OfflineStatus` 构造，不能携带发送实体的 b2；只有实际连接自己的 Join 可以提供该数据。快照对 b2 和 RF 原始数组分别复制，避免共享修改。

## 原始指令执行证据

[audit_radio_ax_state.py](../tools/audit_radio_ax_state.py)实际执行固定 V4 固件中的 init/check、Join/master 协调器、SQL writer；SQL writer 的输出又交给原始 restore callback。结果保存于 [native-radio-ax-state-evidence.json](native-radio-ax-state-evidence.json)。

- 1,152组状态序列，每组执行 Join → master → Join → master，逐步比较8字节和 update2 请求。覆盖全部64种型号位组合、0/1/255/2及混合初值、AP 报告255、重复回调。
- 24个协调器场景，覆盖 main70、b2 缺失、无结果码/成功/失败、checksum 同异；两个射频分别经过原始 AX 函数，记录 update/get/set/send 次序，检查采用同一个 radio1 型号位。
- 256组 SQL 写回再恢复场景，每个字段遍历全部字节取值；原始代码选择 on/off/null 和有符号 GI，Go 比较恢复后的八字节。格式化、SQLite索引查询/执行和 AP/profile/index 查询均为明确替身，没有运行 SQLite 引擎或原厂服务。

同时修正 [audit_radio_projection.py](../tools/audit_radio_projection.py)：旧脚本只从 `0x680000` 加载常量，漏掉 `0x67b354` 的原厂 `null` 字符串，导致七个文本 null 场景的旧输出错误。现在加载所有原始段、断言该字面量存在并重跑111个恢复场景，更正七行证据。Go 比较范围现在为86个正常场景和9个 SQL NULL 失败；16个 kick profile0 场景继续只作原始证据。

[状态测试](../uacgo/admin/radio_ax_state_test.go)还覆盖保存失败、旧 epoch、模板隔离、重连、启动/备份恢复、仅标量编辑和完整编辑、缺失记录初始化及 wire mask；通过 loopback AP 连续执行20次主链路回调，检查不重复静态 RF/WLAN/marker。它是有限次数的模拟验证，不是长期实机运行。[Join测试](../uacgo/cweng/radio_ax_state_test.go)检查实际 b2 解析、快照所有权和合成库存隔离。[型号测试](../uacgo/admin/model_radio_test.go)把既有144个原始 common 初始化结果扩展到八个 AX 字节。

## 仍未证明的范围

- 旧 Go 配置已经把未设值压成布尔值时，来源信息无法凭现有文件恢复。没有自动猜测或改写现网配置；需要重新转换原厂备份才能保留这些来源状态。
- 原厂 FF→FF 的 b2 写入仍请求 update2，纯转换函数已匹配这一事实。Go 对没有字节变化的已存在记录不发布配置版本。静态反查显示 update2 经 `rdmgnr_db_work_task` 的 case2 进入 SQL cfg update；该工作线程、SQLite触发器和完整异步时序没有在本批执行，不能将最终字节比较称作线程级等价。
- 不完整/稀疏型号库、损坏 RF 记录、监控射频、全部模板部分编辑组合、同一连接能力替换交错，以及恢复时正在运行的原厂数据库线程仍需单独核验。
- 总提交仍是 JSON marker，完整原生 RF/WLAN/IP 投影未接入。后续[WLAN复查](wlan-cache-reuse-review-20261208.md)已移除本地12秒等待；完整DB解绑/发送时序、实体驱动、无线/有线回传切换和长期运行未验证。因此不能宣称整个 AC 已完全对齐。

验证：全量普通/race各860个顶层测试通过，含子用例1299项，2跳过、16包通过；147个合同的582个具名测试均与两份全量JSON的通过事件逐项匹配。`go vet`、纯Go构建、267个生产文件的双向索引和固件指纹检查通过。浏览器reported/full两组各34页回归通过，无脚本错误，并检查完整RF提交不带旧 `native_ax_state`。日志位于忽略目录 `.local/ac100/mesh-review-20261208/ax-state-*`。
