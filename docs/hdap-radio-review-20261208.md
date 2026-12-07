# HDAP 射频继承与回调核验（2026-12-08）

后续已修复复制名称及提交后Reset，原指令报告扩为160场景/15指纹；WLAN绑定与完整reboot callee仍未完成，见[复制续查](ap-copy-review-20261208.md)。本页1036项等数字记录RF批次，后续验证另记。

本批依据 V4 UAC 原始指令，补齐 HDAP 射频继承、模板角色门禁和信道写入差异。源码修改未部署，不涉及现网配置、AP重启或回传切换。完整等价仍未证明，尤其是下面已确认的完整复制差异。

## 已修正

- `rdmngr_db_rd_inherit@61c77c`先复制父级72字节配置，保留运行态尾部，再由`rdmngr_db_do_relativity@61b9ec`向同radio的HDAP对端复制窄字段：模式、带宽、DCS、最大人数、WMM、广播Probe和RSSI限制/踢除门限。功率、启停、ShortGI、EDCA、准入及其他时序保持对端原值。无对端射频时跳过。
- 继承的信道映射为1→11、11→1、149→161，其余高频信道→149；2..13除11→自动，自动保持自动。高频映射只在继承标志为-1时发生，不能套用到所有射频编辑。
- 创建模板按low/high顺序形成最终RF；第二端Join和进程重启保留已完成的RF结果，不重套后来修改的模板。原厂DB创建helper会让调用者的可变快照peerID暂指向low ID，因此第一次继承可能是自身关联；第二次继承后最终low=11/high=1。
- 模板控制参数/分组仅对角色0..3生效。普通RE可以借用模板名称前缀，HDAP RE连模板都不查。RF继承和复制跳过关闭的父射频，保留目标默认/旧值；遍历目标radio数量。
- HDAP 2.4GHz公共默认带宽是20MHz；后续型号RRST仍可覆盖。手动编辑和V4 RRM信道应用将2..13除11写为自动。RRM任务记录改为实际保存值，避免永远等待不会应用的信道6。只改功率不映射旧信道，恢复/master/共享高性能setter不作全局归一化。V6 RRM的同类写门禁尚未由本批证明。
- AP复制增加原厂型号/目标角色门禁；kind2 HDAP还检查存储名称长度和末字节方向。目标身份在库存串行锁内读取，避免注册/删除后使用旧peerID。复制RF使用上述窄字段联动。

## 证据与边界

RF批次首次报告为158个场景、13个函数指纹（链接的[报告](hdap-radio-evidence.json)已含后续追加）：窄字段转换39、DB继承7、RRM写入68、RF监听器12、模板角色9、复制选择23。实际执行的原函数为`rdmngr_db_do_relativity`、`rdmngr_db_rd_inherit`、`uac_rdmngr_chnl_pwr_modify_by_rdid`、`rdmngr_api_for_apmngr_inherit`、`rdmngr_api_for_apmngr_copy`、`apmngr_hdap_add`、`apmngr_ap_copy`；其余指纹是静态依据，不能算原函数执行。

[执行工具](../tools/audit_hdap_radio.py)明确替代索引、型号分类、容量和容器查询、锁及memcpy。RF监听器的继承callee在该组被替代，其真实指令在独立DB继承组执行。没有运行SQLite服务、完整监听器链、驱动或真实AP。RRM共享同AP关联策略也在该工具中被替代。

[身份生命周期报告](hdap-lifecycle-evidence.json)仍为330场景/19指纹，新增记录真实DB helper返回后调用者快照的peerID，证明上述low ID别名。该组数量没有因新增字段而增长。

全量Go普通/race各1036项通过、2项跳过，均覆盖16个包；vet及纯Go acd构建通过。7个新增根测试绑定至4项新合同。合同/指纹检查不是全路径等价证明，原始指令隔离执行也不能替代实体AP行为验证。

## 尚未完成的差异

1. 原厂`apmngr_ap_copy@531ca8`成功后将源名称交给配置setter（HDAP先去3字节后缀），通知event8，最后调用`apmngr_ap_reboot`。RF批次当时Go仍保留目标名称并热下发；后续名称和Reset修正见页首链接，独立WServ监听器仍未完成。
2. Go为原子保存提前计算最终RF；原厂在两端初始化/继承回调之间逐步创建记录。最终RF相同，不证明每个中间监听器、记录存在期及WLAN读取结果相同。
3. WLAN有独立`_uac_wserv_ap_inherit`、`_uac_wserv_ap_copy`，前者也按目标radio数量及父射频启用状态过滤，后者同步绑定列表再同步到RE。尚需沿真实callee和监听器顺序继续核对，不能因没有直接peer字段引用就断言无联动。
4. Leave的保留/删除、对端仍活跃时的`apmngr_db_try_delete`以及射频运行态回调未在本批修复；异构/部分能力数据和中间失败路径也不属于穷举完成范围。

仍保持完整对齐目标；本批提供可复核进展，不作为完整Mesh等价或长期实机稳定性结论。
