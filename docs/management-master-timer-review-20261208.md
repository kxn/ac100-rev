# 管理主控回调与心跳事件复查（2026-12-08）

后续日志、telnet和proxy生产者及动作的最终SQL分支见[管理服务续查](management-services-proxy-review-20261208.md)；本报告的“未完成范围”描述当时边界。

本批只修改源码及离线证据，未启动、部署、重启或写入现网AC/AP。上一批已提交的全局模式广播之外，本批继续修正管理主控的发送边界、独立心跳事件、LAG/region包分组及主控账号命令。整体行为对齐仍未完成。

## 原厂入口和已修差异

`apmngr_multilink_switch_to_master@52d47c`依次调用基础配置、AP-log、LAG、telnet、region，成功后处理proxy/移除standby。它按各sender的立即返回值短路；不会等AP的ACK再开始下一个子命令。基础sender `apmngr_pkt_config_update_request_pkt_send@5590c0`在`serv_packet_send(...,1)`成功后调用`_apmngr_pkt_set_arg_timer@5550bc`投递独立manager事件。基础发送或timer投递失败，当前管理回调退出；外层multi-link遍历仍执行其他模块的回调。

Go原来将基础配置、LAG和region混在一个request中，等AP响应后更新心跳状态，失败再按30秒轮询重试。现在已建模的三部分分别按基础配置→独立echo事件→LAG→region提交，ACK只更新独立诊断；失败的立即返回值与迟到的AP结果分开保存。回调尝试一旦消耗，同值轮询不再重复；同一master的resync收尾保留已受理部分，新master才重放。所有子请求共享不可复用的回执身份，旧回执不覆盖新master的同值配置，后一个成功也不抹去前一个拒绝。

原LAG sender还存在一个返回值细节：`apmngr_pkt_lag_config_update_pkt_send@559a9c`没有把`serv_packet_send`失败写回最终返回的creator结果，因此组包成功时提交失败仍返回0、继续下一个管理子命令。Go保留这项返回行为，同时保留blocked诊断。LAG与region只发给原role mask`0x15f0000`及各自能力71/65的接收者；基础配置使用自己的全角色地址门禁，仅role5直接跳过，不能借用漫游role过滤。

原`apmngr_lag_config_edit@52d390`先把存储的逗号文本转换成编号字节，LAG sender按数量复制这些字节。Go先前误把文本本身放进a3，现为编号字节；空列表仍保留原sender的字面量`"0"`后备。本批独立执行LAG sender及creator验证了普通/大编号/空列表以及提交失败。

基础公共元素的顺序恢复为05→3c→0c→17；原厂master传入element producer的参数是0，不附加接入阶段的3d账号。主控账号改走capability79的a9、algorithm1及原厂替换编码；Config Status阶段保留自己的3d。脚本执行原`apmngr_encrypt_alg_md5_v2@558e70`，对照同一明文输入在capability79有/无时的分支及元素值。

## 心跳的长期语义

原V4 `cw_ac_data_manager_timer_event_process@589640`调用`cw_fsm_ac_echo_interval_set@59d378`，仅写session+0xd0。V6对应完整函数执行结果相同。它不清零+0xc8的Echo miss计数、不写+0xcc离线门限、不取消或重新安排当前计时器。

Go原`SetLiveness`同时修改两个门限、清零计数并重新定时，频繁主控重放或编辑配置会推迟离线检测。现以`QueueEchoInterval`投递独立FIFO事件，不排在等待ACK的CAP包队列后面，不在持有Manager锁时获取session锁。事件持有原连接引用，处理时只写间隔；老连接关闭后不会改到同MAC的新连接。当前已挂起的timeout仍有效，下一次重设timer才使用新间隔。

private05第二个值是下发给AP的参数，不是AC的本地miss门限。原V4/V6 setup均写本地门限5；Go不再在Config Status或管理编辑时用该参数改写AC门限。

multi-link事件监听器忽略主控汇总返回值，再独立调度checksum。管理、均衡、频段引导的已消费运行控制诊断因此不能阻止独立RF/WLAN标志及其摘要回执。Go仅对已追踪的运行控制解除此耦合，其他未迁移生产者继续保留各自的完成规则；没有用一次成功摘要证明这些运行命令被AP驱动执行。

## 证据与验证

[原厂隔离执行脚本](../tools/audit_management_master.py)及[固定证据](native-management-master-evidence.json)包括：

- 14个V4管理入口场景：普通/role5与基础提交、echo投递、AP-log、LAG、telnet、region的立即返回失败。基础sender、公共element producer及timer helper执行原指令；其他管理子入口是明确替身。
- 6个V4/V6 setup/timer事件场景：间隔0/19/37，本地门限均为5，session范围除间隔外字节不变，原miss计数4保留。
- 6个原LAG sender/creator场景：编号与空列表、提交成功/失败。没有用Go生成的数据代替原sender输入。
- 2个账号能力场景：原替换编码及master sender均执行，捕获传入元素序列化器的a9头、用户名、编码密码。libc及最终序列化为替身，不冒充实际驱动应用。

Go真实loopback检查管理多包在首ACK被持有时已提交，基础/聚合拒绝不截断漫游、不被后续成功覆盖、不被过期诊断触发重试；同master resync不重复，新master重放并隔离老回执；基础队列失败停止后续且消耗回调。Go还逐项比较原基础/账号/LAG元素值。Engine检查在普通CAP请求持有ACK时，128个独立echo事件全部按顺序完成，保留miss计数与同一个pending timer，原timeout继续使静默AP离线；老epoch不能更新替换连接。

集中定向race首轮74项顶层通过，唯一失败为新测试漏计正常的均衡26；纠正完整场景调用顺序后，该测试及新增摘要独立性等5项定向race通过。随后单独加强的128事件FIFO检查通过。未运行全量普通或全量race。追踪索引检查不作为行为等价证明。

## 未完成范围

此批没有声称整个管理回调已完全实现。AP-log、telnet、proxy仍缺完整原厂DB配置及生产者；本批不会捏造这些字段的值来发送。基础配置还有RFMode/USB、LED及其计划、端口/可选元素的完整来源与顺序，Mesh父子region选择及恢复/编辑的独立入口需继续核对。legacy JSON摘要后备与真实长期运行同样未在本批消除。上述缺口继续属于总对齐目标。
