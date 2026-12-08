# 无 producer 的首次 checksum 观察与旧配置快照

本批只修改离线代码、使用 loopback AP 验证并提交推送；未部署、重启或操作现网。

核对原厂 `apmngr_checksum_update@0052bd24`、`uac_wservice_ap_enter_run@005dd9fc` 与此前固定的 [发送器执行证据](checksum-dispatch-evidence.json)、[WLAN/RF 回调证据](wlan-radio-checksum-callback-evidence.json)。`checksum_update(...,0)` 只计算并更新 DB；匹配摘要的首次入 RUN 走 type-init，通用的 Go 批次结束观察不是原厂发送 producer。本批未重跑未改动的全部固件向量。

修复这条链路的缺口：

- 完整 native 来源下，既无 WLAN/RF/IGMP 发送触发、又无历史回执时，不再凭批次结束额外发送 private41。有效的同连接 AP 上报摘要与当前摘要相同，记录 `verified`；未匹配则 `waiting_report`。两者均不冒充命令 ACK，也不证明驱动已经应用。后续同版本上报可以完成本地确认，真实 producer 即使摘要相等仍按原规则发送。
- Mesh 强制写入 AP 本地开关只推进配置分发代数，不触发新的 master epoch。提交入口、锁内发送边界以及观察／本地结算边界现在检查快照代数，防止旧批次绕过该更新后写回旧摘要或结算旧快照。原有普通配置 writer 的 master 失效机制已存在，未将其误报为新缺陷。
- provenance-only 的 native WLAN 字节刷新不改变分发策略代数。有效快照仍保留一次性求值的计划启停及策略，但计算摘要时读取当前 DB 保留字节，防止旧快照覆盖最新原厂来源。RRM 的每 RF 阶段视图与删除前 checksum 来源保留机制不替换为最终配置。

一次相关 race 验证通过：新观察场景、checksum 物理回执、业务 timer、原始 native 摘要字节、删除 checksum 来源、匹配摘要的运行期重放，以及 Mesh 本地强制写入。锁内边界复核后只重验受影响的观察／旧快照用例，没有执行全量测试。测试是这些已定位差异的回归验证，不代表完整原厂固件或驱动的等价证明。

[新增用例](../uacgo/admin/checksum_observation_test.go)覆盖首次空／畸形／不匹配／匹配报告不发包、不虚报 ACK，同版本新报告完成观察，真实后继 producer 仍发送，跨连接报告不复用，真实 Mesh DB 更新后的旧快照被拒绝，以及 raw MLO 值不同但策略 boolean 相同时采用最新 native 字节。

仍未完成：缺少 native DB 字节的 `legacy-json` 兼容分支、完整 listener／manager／驱动交错的端到端证据和实机长期行为。没有将这些已知边界说成完全对齐。
