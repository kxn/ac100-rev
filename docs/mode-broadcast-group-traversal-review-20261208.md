# 全局模式广播与组/AP遍历复查（2026-12-08）

本批仅离线修改，未部署、启动现网控制器、重启或写入AP。修正全局模式切换的两轮遍历、单AP发送失败的返回值、名单顺序及随后的ACS启动；整体协议和策略对齐仍未完成。

## 原厂实际路径

`check_cur_wireless_network_mode@486994` 在实际模式变化时调用 `wireless_network_mode_change_handle@484624`。后者存储新模式、重置ACS，再执行两次 `apmngr_db_foreach_proc@5382e4`：第一次为所有组/AP调用9d wrapper，结束后第二次才调用57 wrapper。根入口成功且转为1时，立即调用ACS，不等轮询tick或AP ACK。

`apmngr_db_foreach_proc_by_group@537ff4` 复制组成员列表后执行回调，普通非零返回继续；只有返回2才停止。9d wrapper将sender失败转为1，57 wrapper也将内部失败转为1。全局函数只检查foreach是否返回-1，因此这些发送失败仍会进入57遍历，根入口仍返回0，转1时仍进入ACS。此前Go将单AP发送成败当作全局阶段的继续条件，不一致。

组列表按插入顺序，成员按当前链表顺序。`apmngr_db_entry_group_join@53fc64` 删除原节点，再经 `_apmngr_db_entry_group_insert@533e84` 插入目标组；真实AP排在组尾。返回原组仍是新的组尾位置；仅换CAP连接不删除AP DB节点。原Group/AP配置表均以独立的 `seq INTEGER PRIMARY KEY AUTOINCREMENT` 保存创建顺序，`group_id`/`entry_id`只是唯一列，不能按这些ID或MAC重新排序来代替原列表。模板节点被插在真实AP之前，在本批无CAP的模板情况下不产生9d/57发送。

## Go修改

全局两轮发送现在位于成功的配置发布之后、同一个Manager锁内，先对所有AP提交9d，再对所有AP提交57。不依赖各AP工作线程的调度；每个实际调用都保留独立的提交和回执身份，快速A→B→A不会因最终值相同而吞掉中间两轮。单AP提交失败保留blocked诊断，但依原厂wrapper返回1继续遍历；AP迟到拒绝也不改变原全局返回值。

删除旧的逐AP `ModeTargets` 和前置漫游阶段。普通主控仍在统计55之后运行自己的66/[9d]/57回调，全局模式生产者只运行自己的两次遍历。进入模式1时在这两轮之后立即启动ACS；全局wrapper的发送失败不会被后来的诊断再次解释成ACS前置失败。ACS接收者和9b提交同样使用组/AP顺序及角色/主链路门禁。

新增运行时组/成员列表，以配置中的SQL/profile顺序初始化，处理后续组创建、移组、AP删除与重建，保留不变成员的位置。AP连接更换保留DB列表位置，显式DB删除清除旧位置。旧Go库存若缺少对应profile顺序，只能按entryID重建缺失记录；这不是对未知原厂运行历史的恢复证明。配置恢复会重新初始化列表。名单状态不成为第二份可编辑配置。

普通主控的9d门禁也另行修正。V4/V6完整主控回调在兼容模式都跳过RF-info/9d；保存或从原备份导入`default_roam_cnt/default_silence_time`只是提供数据，不代表普通兼容主控应发送9d。旧Go对V4非空Silence或V6兼容模式仍发送9d，匹配checksum的主控重放还可能重复这条额外指令。现在只有实际模式1的普通主控发送9d，真正的全局模式切换仍有自己独立的9d生产者。这个差异已证实，但尚未通过现网证明与X300Pro漫游迟缓的因果关系。

同批继续修正较早的频段引导和均衡发送边界。`band_navigation_wtp_packt_send@55f244`和`balance_multilink_callback_balance_wtp_add@4596d4`的发送器都在`serv_packet_send`提交后返回，不等AP回复。Go现在也按提交推进，AP迟到拒绝不产生30秒业务重试，同一master的resync保留已受理请求，新master才重新执行。`balance_packet_send@45802c`在同一request内附加26和可选3e；旧Go拆成两条逐条等待，现已合并。诊断仍保留AP拒绝、提交失败及频段引导EffectiveEnabled，旧回执不能覆盖新master的同值请求。

## 原厂执行及验证范围

[隔离脚本](../tools/audit_mode_broadcast.py)执行原厂全局协调器、两层foreach、两种callback wrapper、真实链表初始化/插入/遍历/移除、实际AP移组和漫游DB读写。MIPS PIC入口设置真实ABI要求的T9；未用Python排序替代任何原生链表操作。分配/释放、锁和libc、CAP/能力查询、最终9d/57发送函数体、UCI/system及ACS入口为明确替身；没有执行系统命令、启动固件线程或打开网络连接。未知的外部callee直接报错。

[32个场景](native-mode-broadcast-evidence.json)包括非ID排序的组/成员、移组后返回原组、离线/能力/角色、早/晚发送失败，以及所有可发送AP的两轮sender均失败。后两例原foreach均返回1，全局根入口仍返回0；转1仍到达ACS。证据保留全部函数和链表范围指纹。

Go逐项核对32个场景的callback顺序；只有故障输入相同的两例才比较phase返回值，其余不拿不同故障输入的结果冒充等价。实际loopback AP另验证：配置保存本身已将所有9d放入队列后才提交任何57，持有首AP ACK不阻塞其他提交，模式1立即进入采集，快速ABA保留每轮，旧连接的ACK不能满足新连接，重连/删除/重建不污染列表位置。跨AP物理网络收包顺序不被当作跨AP调用顺序的证明。

本批55项相关顶层race回归通过，另有针对性普通回归。检查包含此前主控重入、配置时序、自动模式、采集和工作信道路径；未运行全量普通或全量race。源声明和文件分类检查只作为追踪索引，不作为行为等价证明。

后续集中增加的证据与验证：

- [普通主控模式入口脚本](../tools/audit_roam_master_mode.py)执行V4/V6各6个配置/实际模式组合，共[12个场景](native-roam-master-mode-evidence.json)。工作信道、RF-info、9d/57入口及DB读写是明确替身；不证明这些callee的序列化或驱动执行。AP计数固定为低值，不涵盖自动模式超阈值分支。Go比较全部V4及已开放的V6兼容模式，未开放V6保留的0/1功能。
- [频段/均衡脚本](../tools/audit_early_master_controls.py)执行原wrapper及完整sender，共[16个场景](native-early-master-controls-evidence.json)，涵盖启停、无接收者及提交失败。元素追加、组包、CAP查找和最终提交为替身；捕获原sender传给元素追加器的类型和值及request边界，不冒充执行了驱动或ACK。
- 普通主控9d门禁调整后的23项定向race通过；频段/均衡整条路径修完后集中执行54项相关顶层race通过，含前述广播、主控重入及下发时序。新Go检查对照可发送/提交成功的4个原厂packet分组，另以真实loopback覆盖持有首ACK仍提交漫游尾部、26与3e同包、双拒绝后轮询不重发、新master同值请求不被旧回执覆盖及提交失败不被轮询复活。未重复执行无关全量。

仍未据此证明所有入口、运行历史和驱动执行完全等价。较早优先级121管理回调的多子命令短路、原生记录来源不足时的legacy JSON摘要后备及真实长期运行仍需继续核对。管理回调仍有同步等待，不能把本批频段/均衡的结论扩展为全部主控生产者均已对齐。
