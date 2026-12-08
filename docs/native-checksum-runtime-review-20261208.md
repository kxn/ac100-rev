# 原生摘要运行接入与提交调度边界

最新后续见[WLAN发送回调复查](wlan-worker-checksum-review-20261208.md)：具体绑定已按DB槽位散列，不再保留两批迁移的未发送目标排除逻辑；删除前摘要来源与Join刷新也已接入。

后续已接入提交定时器及其重连/删除生命周期，见[配置提交定时器接入与剩余边界](checksum-timer-runtime-review-20261208.md)。下文保留本批当时的状态和证据边界。

本批未部署或修改现网。此前只有原生记录投影和独立 serializer；现在 `commitAPWithChecksumConfig` 在来源完整时实际发送原生摘要。尚未完全替换旧路径，也未完成提交定时器对齐。

## 运行链路

[适配器](../uacgo/admin/native_checksum.go)从未按 wire 能力过滤的配置、原始 RF/WLAN/IP 来源、速率策略和 AP 本地 WLAN 编号构造 `V4ChecksumDatabase`。射频关闭时不读取其无用来源；role5只贡献RF；cap63保留关闭的已配置绑定；绑定 VLAN 覆盖全局 VLAN。地区字节和 SSID MLO 支持状态保存在 AP 身份中，支持导入、备份、恢复及 Join 的置1保留行为。Join同时保留cap83缺b5、cap59缺90时跳过尾部MLO更新的门禁。在线地区设置保留最新 DB 字节，撤销 Go override 时不复活旧备份值；旧 epoch 不得更新它。恢复既有身份的来源变化会取消旧提交批次。

`reconcileAP` 将原配置单独传给提交适配器，管理完成状态仍沿用既有 effective view。`checkpoint` 对已经算好的16字节摘要直接编码，不再把它重新转成 JSON。连接时间、配置版本、批次号、客户端名称、其他 AP 的配置都不进入原生摘要。

Go 的保留槽位释放仍可能把一次 slot move 拆成两个批次，因此不能提前散列未下发的目标槽位，否则第二批可能重复相同 marker 而被 AP 忽略。本批将未 staged 的目标排除，让实际 ADD 后的摘要发生变化。这保证两批的 marker 身份可区分，**不证明这种拆批时序与原厂一次业务操作相同**。

来源不完整时明确记录 `configuration.checksum_source(format=legacy-json, unresolved_source=...)` 并保持旧路径，不伪造 padding，也不称作 native MD5。旧 Go 数据、未保留的隐式关闭绑定、在线 PSK 编辑的443..445栈字节等仍可能触发该路径。它是待移除的过渡逻辑，不能据本批声称总摘要已完全对齐。

## 原指令与针对性验证

[适配器证据](native-checksum-adapter-evidence.json)的48个选定组合运行原注册、RF/WLAN/IP迭代、贡献回调和原MD5。输入使用先前已执行的SQL WLAN记录、速率投影记录、两个RF来源、跨射频/slot的不同VLAN，以及启用和关闭的IP槽。Go从typed配置重新构造整个快照，逐例比较总摘要。该脚本的模型/查址/分配替身边界继承原checksum harness；不是完整固件或实机测试。

[针对性回归](../uacgo/admin/native_checksum_test.go)验证实际 private41 payload、来源缺失拒绝、role5跳过无用模块、来源只读、跨会话/标签/其他AP配置不改变摘要、两批slot move、关闭绑定、AP来源备份/恢复、Join置1保留、地区写入持久化和旧epoch隔离。

本批仅运行相关管理、绑定、重连交错、下发顺序和新增摘要回归；相关 race 回归通过。未再执行整套普通/race回归，也没有用旧全量结果证明本批行为等价。

## 本批确认但尚未接入的定时器差异

[定时器隔离脚本](../tools/audit_checksum_timer.py)实际执行 `apmngr_entry_timer_start`、DB timer-start/time-set、默认值 getter和到期 callback。[32个分支组合](checksum-timer-evidence.json)确认：

- 固件默认值为10秒、gap3秒、max60秒；已有首更新时间时，重装为本次10+3秒。首更新时间不随重装推进。
- 超过60秒才走立即发送分支，恰好60秒仍重装；时间差使用32位无符号运算。
- 排队的timer payload复制当时的16字节摘要；到期后发送该快照，再停止timer、清首更新时间。立即发送分支和到期分支都忽略sender失败，仍做清理。
- 原DB timer-start底层新增timer返回-1时仍对上层报告成功；隔离脚本记录该故障，不把它当成可靠调度保证。

Go当前仍在批次尾部提交，尚未接入上述延时、重装、首时间上限和摘要快照生命周期。不能把AP收到marker后的约330ms缓存回调，混同为AC发送marker前的10/13秒调度。后续须连同各producer何时请求timer、直接checksum发送分支、RRM排除与重连取消一起接入，不能统一增加一个10秒sleep。

## 同批组播门禁修正

[228个原指令分支组合](multicast-dispatch-evidence.json)覆盖enter-RUN协调器、初始helper、变更producer、per-AP callback与packet sender。初始启用计数为零则跳过，运行变更则发送零计数清空。Go不再用跨会话历史ownership决定清空，改为绑定当时recipient会话的变更事件；过滤master/role0x15f0000/cap43，仅提交成功后标记摘要更新，初始helper不单独dirty，旧ACK不消费新变更。Go直接比较9个正常向量的发送次数/条数，其余故障向量证明原控制流；不是所有故障语义已实现。
