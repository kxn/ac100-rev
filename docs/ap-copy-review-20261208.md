# AP 复制完成动作核验（2026-12-08）

后续已补复制事件的WLAN槽位、VLAN、role5与全部后代同步，并加入提交结算后的槽位搬迁，见[WServ续查](wserv-copy-review-20261208.md)。本页为名称/Reset批次历史，未完成项的后续状态以该续查为准。

在`baa91e7`的RF修正后，继续修复原厂完整复制动作中已确认的名称和Reset遗漏。修改未部署，测试仅连接本机随机UDP端口的模拟AP，没有向现网AP发送复制、配置或Reset。

## 原厂路径与修改

`apmngr_ap_copy@531ca8`读取目标记录并检查型号/角色/HDAP名称方向；把源名称交给配置setter，HDAP先去最后三字节；setter成功后通知event8，随后调用`apmngr_ap_reboot(target,1,1)`。位置从目标保留，不能把旧Go“保留目标名称”的行为当作原厂策略。

Go现在复制源名称；HDAP调用已有双端setter，精确去三字节，不重复删除基础名中类似`_02`的内容。位置和分组保持目标原值。所有目标验证和配置原子保存完成后，才向在线目标排队Reset；捕获并固定原AP会话，防止重连接替的会话收到旧复制的Reset。批次任一目标无效或保存失败时，没有Reset且不发布部分配置。

`apmngr_pkt_reset_pkt_send@55ad74`在mode1构造类型0x11，不附带厂商0x23复位元素，随后`serv_packet_send(...,1)`；Go使用同类带ACK的Reset17队列，而非AP原生Web的整机重启接口。成功入队不是AP已完成重连。队列提交失败会在响应`reset_errors`和事件中记录；界面明确名称复制及重新接入影响，错误时显示已保存与重连指令提交失败。

## 验证

[原指令工具](../tools/audit_hdap_radio.py)的复制组现为25场景：新增普通/HDAP配置setter失败，验证只调用edit、不通知event8、不reboot；成功场景还验证调用次序`edit → event8 → reboot`。整份[报告](hdap-radio-evidence.json)为160场景、15个指纹。实际执行的原函数仍是[RF报告](hdap-radio-review-20261208.md)列出的7个；新增reboot与packet sender指纹是静态依据，原厂完整reboot callee及设备没有在该工具中执行。

全量普通/race均完成：各1039项通过、2项跳过，覆盖16个包。121项合同、490个具名测试均在两份全量执行记录中找到通过事件；指纹与文件覆盖检查、vet及纯Go acd构建通过。

界面回归以归档API数据和模拟写入完成两套能力场景，各34页，写入回归36/79次、脚本错误0；新增名称/重新接入提示断言通过。完整回归后追加的旧会话Reset拒绝断言另经定向race验证通过。

Go模拟AP回归直接观察Reset时已落盘的名称/位置，且先经过无效批次和保存失败，最后只能收到一次Reset；HDAP离线回归覆盖基础名自身含后缀及双端传播。原普通复制回归的名称期望改为源名称，保留射频层与批次原子性校验。已有引擎的固定会话队列测试负责旧会话隔离。

## 未完成

原厂event8的`_uac_wserv_ap_copy@5d76c4`先`wserv_db_ap_sync_bind_list`再`wserv_db_sync_wlan_to_re`。创建继承的`_uac_wserv_ap_inherit@5dc4fc`则按目标radio数量，跳过关闭的父radio，并以`wserv_db_rd_inherit@5f1024`复制WLAN槽位及服务/VLAN反向索引。这些绑定/子节点同步尚未移植，不能据本批名称和Reset修正声明完整AP复制已对齐。

原厂reboot还按运行态、确认状态、主备链路地址决定保留/删除条目及发送目标。Go本批保留库存、只向当前在线目标的固定会话排队；未确认/离线删除、双链路及原厂监听器中间状态仍需继续核对。Go整批原子提交与原厂逐目标提交也没有宣称相同失败语义。
