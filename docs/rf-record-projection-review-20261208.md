# RF 原生记录来源与动态信道保留复查（2026-12-08）

本批补齐原生摘要的一段输入：将未按 AP wire 能力过滤的 Go 射频配置转换成原厂 `RFEntry[8:58]` 的50字节记录。**运行时总提交仍使用 JSON marker，尚未切换到原生摘要。** 未部署、重启或写入现网。

## 实际修正

1. 原厂 `rdmngr_db_init_comPara@619f34` 不修改 RSSI 接入限制、弱信号踢除开关与阈值四字节，原 Go 型号重置/频段初始化却会清除这些偏好。现在从未过滤的继承配置读取并保留；即使旧能力隐藏了 RSSI、新能力发生变化，保存也不会丢掉原偏好。最新编辑值优先于旧导入记录，不能用旧 raw 字节覆盖新编辑。HTTP 完整 RF 编辑仍验证设备是否支持 RSSI 控制，存量元数据不能授权新的不支持设置。
2. 原厂信道 `0` 与 signed16 `-1` 虽然都能下发为自动信道，其数据库值并不等价。`rdmngr_db_do_relativity@61b9ec` 在继承 flag=-1 时把 native0 映射为149，而 -1 保留自动。现在保存来源并按该分支处理。显式 HTTP 自动编辑写入原厂的 -1；RRM channel setter 写回新的原生值，TPC-only 保留原值。RRST 及 Mesh 的改信道路径同步记录来源。
3. Mesh 跟随 CAP、退出频段跟随、CAP 丢失冻结事实和重启恢复现在保留 `native_channel`。显式 native0→-1 即使公共 channel 都是0，也能使旧冻结覆盖失效。旧冻结记录或旧 Go 配置只有 public0 时，不猜它曾是 native0 还是 -1。

## 数据表示和证据

新增 `NativeRFState` 保存50字节原始区及逐字节 Known mask。SQL 恢复 callback 先清零本地记录，因而其 padding 和被忽略字段有可追溯的零基线；型号 common 重置则保留旧 padding。没有来源的旧 Go 配置不能凭空填零；只有 dBm、没有原生功率等级时也拒绝生成完整 RF 摘要。

- [RF SQL 恢复回归](../uacgo/admin/vendor_import_radio_test.go)将已有原指令证据中86个正常场景的整个50字节及 enable 逐字节比较，另保留9个 SQL NULL 失败比较。native RSSI kick profile0 的16例仍未计入 Go profile 等价范围。
- [原始指令脚本](../tools/audit_rf_record_projection.py)执行原厂 common 初始化384例，覆盖两个频段、AC/AX/BE、启停、型号宽度、HDAP 与四种 RSSI 状态。初始记录使用非零填充；RFEntry 的11/15/29三个 padding 字节和43..46 RSSI 四字节保留，20..21 error ratio 重置为零。传给 init 的指针是完整记录+4，不能将反编译中的 int 指针偏移误当字节偏移。
- 每条初始化结果继续进入原厂 RF checksum callback、注册分发和原 MD5 函数；[Go 转换回归](../uacgo/admin/native_rf_record_test.go)同时比较原生50字节和最终摘要。该链路不含 WLAN 绑定，使用固定原生 rate 记录，不代表总 AP 摘要已接入。
- 原始 peer 变换另执行 native0/-1 × flag0/-1 四例，Go 直接对照其中继承 flag=-1 的两例。其余 HDAP 编辑分支沿用独立证据，不将这两个场景扩大为所有 peer 调用证明。
- Mesh 新增回归走真实 Go 跟随、模式改变、CAP-loss 冻结方法和 JSON 恢复，验证已知来源、缺失历史及显式自动编辑。没有执行原厂完整 Mesh 线程、真实网络、驱动或无线硬件。

脚本中的 AP/型号查询、profile、内存、锁与依赖服务是显式替身；management-rate profile 输入固定为1、型号默认功率为0，未执行原浮点功率转换分支。最终重跑证据与前一轮所有业务字段一致，仅更新范围说明，见[证据](rf-record-projection-evidence.json)。

## 尚未完成

完整 WLAN 服务记录、绑定和 IP 表的 Go 投影，所有创建/编辑/继承回调中的原生字节来源，以及异常 callback 的总摘要语义尚未完成。旧 Go 配置已经丢失的 padding、自动信道来源等历史也不能自动还原。RF 转换器因此会报告缺失来源，而不是返回一个外形正确但未经证明的原生摘要。

完整运行提交、原厂较早解绑 WLAN 槽位与 Go ACK 后释放的差异、paired RE、实体驱动完成和长期运行仍需继续核对，详见[原生摘要流](native-checksum-stream-review-20261208.md)与[WLAN 槽位复查](wlan-cache-reuse-review-20261208.md)。上述检查不足以声称整个 AC 已完全对齐。

本批全量普通/race 各873个顶层用例通过，含子用例1317项、2跳过、16包；149个合同、596个具名测试逐项匹配两份通过日志。固件指纹、268个生产 Go 文件索引、`go vet` 与纯 Go 构建通过。
