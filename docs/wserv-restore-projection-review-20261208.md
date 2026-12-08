# WLAN 恢复回调字段来源复查（2026-12-08）

承接 [RF 原生记录投影](rf-record-projection-review-20261208.md)，本批执行 V4 WLAN SQL 恢复入口，核对 Go 导入配置进入后续下发的数据。发现的恢复解析差异已修复。**这不是完整 WLAN 原生记录转换或总摘要接入；运行时提交仍是 JSON marker。** 未部署、重启或修改现网参数。

## 原厂实际执行与修正

原厂 `wserv_sqlite_load_service@5f89a0` 将 SQL 行传给 `_wserv_for_each_cb@5f70f0`。后者先清零517字节记录，再逐列解析，最终调用 `wserv_db_entry_load`。Go原来统一使用较宽松的布尔转换，不符合这个 callback 的字段区别：

- `enable`、`auto_bind`、`igmp_snooping_enable`、`igmp_snooping_switch`、`igmp_query_switch` 严格匹配小写 `on`。例如存量行的 `enable='1'` 在原厂恢复后为关闭，旧 Go 却打开；`true`、`ON` 也不能当作 `on`。
- `isolate`、`ssidbrd`、`bw_ctrl_enable`、`mlo_switch` 使用整数解析。`'1'` 与 `'0'` 是本次比较的有效布尔值，文本 `'on'`/`'true'` 的整数结果为0。Go不能对这些字段套用文本开关规则。任意非0/1整数、整数溢出和畸形数字前缀的全部语义未由这些用例证明。
- SQL 恢复的 `igmp_2g_rate`、`igmp_5g_rate`、`igmp_query_interval` 虽写入 ushort，原指令却显式保留低8位。例如查询周期257恢复为1，65535恢复为255。Go现在只在这条恢复路径保留低8位，后续普通在线配置仍按16位传输；没有把该恢复规则推广到在线 JCS 编辑。
- 任一列值为 SQL NULL，原 callback 都失败，包括只识别而不使用的 `priv_key`。Go现在在配置转换发布前拒绝该行，不再把 NULL 当作空串或0。

转换拆到 [convertVendorService](../uacgo/admin/vendor_import_service.go)，原产品范围中的 open/PSK/WPA2-WPA3 与不支持认证类型的报告规则保持原有边界。本批没有添加 enterprise 支持。正常原厂导出如果一直使用规范值和不超过255的周期，本批字段变化可能不会改变它的结果；不能据此认为已经找到现网漫游问题的原因。

## 隔离证据与验证范围

[脚本](../tools/audit_wserv_projection.py)执行原始 `_wserv_for_each_cb` 指令，共101个场景：12个正常 open/PSK/WPA2-WPA3 与开关组合、25个严格文本开关、16个整数开关、12个 ushort 低8位边界、34个逐列 NULL、1个最终 DB load 失败和1个未知列。全部517字节保存在[证据](native-wserv-projection-evidence.json)。

SQLite 行枚举、libc 字符串/整数/内存操作以及最后的 entry-load 服务由显式替身提供；所有直接 callee 使用精确白名单，新调用不能默认成功。原 callback 确实执行了字段解析和 record 写入，但没有运行 SQLite 引擎、原 DB 存储服务、完整控制器、packet serializer、摘要 callback 或 AP。

[Go 回归](../uacgo/admin/vendor_import_service_test.go)直接比较65个成功场景中的产品支持字段：服务编号、SSID/描述、编码、enable/auto-bind、默认 VLAN/频段、隔离/广播/MLO、PSK union、限速和 IGMP 参数；另比较34个 SQL NULL 失败。这不是整个517字节逐字节等价声明。原最终 DB load 失败的中间状态不映射到 Go 存储；未知列继续沿用现有跨版本导入报告策略，没有假称这两条异常分支相同。

完整合成加密备份还验证了 `query_interval=257`、速率262/280恢复成1、6/24，并实际进入 `wirelessExtraElements` 的 private72构造器；一个不被产品使用的 `priv_key=NULL` 使整个转换失败、不发布 Config。随后将周期在线改为257，private72保留 `0101`，证明恢复截断没有污染在线路径。

## 后续仍需完成

WLAN checksum 从完整服务记录偏移300开始取206/217字节，还按能力加入 enable/MLO，并替换每个 radio-slot 的绑定 VLAN。后续 [WLAN core复查](wlan-native-core-review-20261208.md)已补typed投影和启动/管理恢复；原PSK编辑存在三个栈来源字节，未知时不能拼零。完整聚合、继承/绑定/槽位和异常callback仍需继续接入。

IP 白名单原生表还包含独立编号、20字节地址对象、relay/enable及保留字节，不能用界面中的 IP 字符串替代。后续 [IP 原生状态复查](ip-state-projection-review-20261208.md)已补恢复与动态 FIFO 编辑/重建；完整 callback 汇总及运行时替换仍未完成，见[总摘要复查](native-checksum-stream-review-20261208.md)。

本批全量普通/race 各875个顶层用例通过，含子用例1319项、2跳过、16包；150个合同中的598个具名测试逐项匹配两份通过日志。固件指纹、269个生产 Go 文件索引、`go vet` 和纯 Go 构建通过。
