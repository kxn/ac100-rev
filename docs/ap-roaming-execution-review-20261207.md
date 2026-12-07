# XAP3007 漫游结果、驱动与多客户端核验（2026-12-07）

本轮继续核查已上线的 uacgo，未调整漫游参数、未重启服务、未修改 AP 或原厂 AC。没有在本轮覆盖的路径中发现新的、已确认需要修改的 uacgo 行为差异。该结论不代表全路径等价，也不代表长期稳定性已经得到验证。

## 固件依据和验证边界

- AP DMS：`18a94b5513a50f71151c6a95b8871125fa2b641000f9b14c0a95690dee75ff51`。
- AP `umac.ko`：`48fc8df4621a0b234cdbff85cea49f01c7672c488869b02ea69ed7c09cc71ce9`。
- AC V4 UAC：`ddc30fd8aa14e206eaa119e403a4ada64584bef84020c825b8c579bfa4153c68`。
- DMS 原始 ARM 指令在 Unicorn 中执行；拓扑查询、BSS 元数据、分配器、定时器注册及最终 ioctl 使用明确替身。未运行 AP 服务或加载驱动。
- 驱动链路通过原始函数反编译、分支和指令指纹核查，未模拟真实无线硬件。驱动 ELF `.text` 偏移与 Ghidra 地址相差 `0x10008`，证据同时记录两者。
- [复核脚本](../tools/audit_ap_roaming_execution.py) 覆盖 19 个场景；[指纹和执行结果](ap-roaming-execution-evidence.json) 可复现。现场私有报文、完整客户端标识和回放数据留在 `.local/ac100/cutover-20261207-204354/`。

## 从 0x59 到空口执行的路径

1. `CWVendorInfo_roaming_result@3d0b48` 的 setter 是 `vendor_roam_result_c@98480`。来源 AP 根据 `SourceAPIndex`、来源射频处理 station；10 字节 AC 候选记录中的 BSSID/信道转为本地 7 字节记录，最多 6 条。来源索引、AP 并集和 station bitmap 的含义与 Go 的 `PrivRoamingCalcResult.AssembleValue`、`calculateRoamingLocked` 相符。
2. 来源 AP 发布 `evtPublish(0x2c, type5/sub4)`，`mapdCapwapMsgCallBk@153404` → `wss_candidate_list_notify@18c04c` → `mdCreateEvent(6,3)`。`wss_steer_register@1a309c` 的监听表 `3d550c` 将其送到 `19a510`。目标 AP 走候选/非候选射频许可和黑名单分支，不代替来源 AP 发 BTM。
3. `19a510` 查询当前 station/steering context，将候选入链表。station 的 BTM 能力位和漫游配置 11v 开关均有效时进入 `19417c`；该函数要求 phase=8、context 有效，撤销旧 phase timer，调用 `193520`。
4. `193520` 在 phase=8 时最多取 3 条候选，补入 BSS 元数据、优先级等字段，调用 `wlan_ioctl_btm_request@307d9c`。后者打包 `0x5c` 字节，经 `307908` 发 `0x2805`，外层 set 命令 `0xe9`。
5. 驱动 `SteerImple_IoctlSetHandle` 的 `case 0x2805` → `SteerSend11vBtmRequest` → `SteerImple_11vBTMRequestSend` → `ieee80211_send_mgmt`。候选上限仍为 3；生成 WNM category=10/action=7，填入 token、请求模式、候选 IE，按 PMF 条件设置保护位。
6. 驱动发送成功后还会调用 `nmsv2_station_roam_guide`，经本地 `nmsEventNotifyAsync(8, …)` 发布引导信息。这条本地回调不能直接当作 AC 已收到 BTM 接受或拒绝的证据。

有一个原厂自身的可观测性限制：驱动 `case 0x2805` 调用发送函数后直接返回 0，没有把内层发送错误向上传递。因此，AC 已发送 0x59、甚至 AP 的 ioctl 返回成功，都不足以证明手机已收到 BTM 管理帧。

## 超时、响应和不支持 11v 的客户端

- `19417c` 成功后将 context 子阶段置 3、增加尝试次数，注册 `19bf18`；间隔读取 AP 内部 runtime 配置 `+0x4c`，不是 AC 发送队列长度。本轮执行器使用显式合成值 7 秒验证参数传递，不声称它就是现网值。
- `19bf18` 的 phase=8/substage=3 最多累计 3 次 BTM 请求。达到次数后，普通 AC 候选分支通过 `19a19c` 重新检查踢除资格；满足后进入 `196310`，否则 `19b1e0` 收尾。
- `19a19c` 使用 AP 实时 RSSI 和发送/接收速率；RSSI 必须**严格低于**配置阈值。现网 5 GHz RSSI kick 开启、阈值 −85 dBm、rate kick 关闭。因此 −84、−85 都不会仅因 BTM 重试耗尽而强制踢除；−86 才符合 RSSI 条件。19 个原始指令执行场景包括这些边界、关闭 kick、关闭 11v、客户端缺少 BTM 能力、0/1/3/6 个候选和 phase 门禁。
- 不支持 BTM 或关闭 11v 时，候选通知走相同的强制踢除资格判断，不会凭收到候选就无条件断开客户端。
- 响应链为 `Steer11vBtmResponseHandle` → `SteerImple_BtmResponseParse` → `SteerStaBtmResponseEventSend`；DMS `wss_event_btmrsp@191184` → station entry listener `18f240` → dispatch `18efd8` → steering listener `19ebf8`。
- `19ebf8` 在有效 steering 状态下把接受记为 context `+2=1`、非零状态记为 `+2=2`。对于 phase=8，非零响应本身不会在该回调里立即踢站；后续 timer/关联事件另行推进。因此“收到 AC 结果”和“手机立刻按建议关联”之间仍有 AP 与客户端执行阶段。

## 多客户端现场对照

历史快照取至约 21:24，时间均为 Asia/Singapore。排除 20:53–20:55 的 AP 重启收敛阶段后，使用历史 `from_ap/from_radio` 区分跨 AP 与同 AP 换频段；不把日志里所有 `roamed` 都算作跨 AP 漫游。

| 客户端 | 观察 | 与 AC 引导的对应关系 |
| --- | --- | --- |
| 联想小新 Pad（末尾 `84:63`） | 20:56:26 楼上2/5G → 楼下/5G | 0x59 后约 78 ms，AP、射频与建议一致 |
| 匿名客户端（末尾 `c1:9a`） | 21:00:11 楼上2/5G → 楼下/5G | 0x59 后约 166 ms，AP、射频与建议一致 |
| 客户端（末尾 `ac:cd`） | 21:05:34 楼下/5G → 楼下/2.4G；21:05:44 回到同 AP/5G | 首次切换约在建议后 238 ms、目标一致；返回 5G 没有对应的新建议，不视为跨 AP 漫游或全程受控成功 |
| X300 Pro | 21:00:59 楼上2/5G → 楼下/5G | 前一条建议目标是楼下/2.4G，不能归为按建议完成 5G 切换 |
| X300 Pro | 21:12:45 楼下/5G → 楼上2/5G | 建议后约 456 ms，目标在候选列表中 |
| X300 Pro | 21:18:06 楼上2/5G → 楼下/5G | 此前 10 秒没有新的 0x59，符合客户端自主切换路径 |
| 其余两例 | `…c2:d6` 跨 AP/5G；`…71:91` 同 AP/2.4G → 5G | 没有对应 AC 建议，不归因于 AC 引导 |
| OnePlus ACE 2V、Intel 客户端 | 持续有漫游报告，未观察到启动后跨 AP 切换 | 没有受控走动轨迹；不能仅凭保持连接判定异常。OnePlus 有一次建议，Intel 尚无选中候选 |

这些时间是 AC 创建结果到收到关联上报的间隔，包含网络和处理时间，不是空口漫游耗时或无丢包证明；时间和目标一致也不能单独证明手机接受了哪一个 BTM。

另将 6 个客户端、截至 21:29:18 的 **300 次已记录筛选步骤**输入原厂 `_nbr_filter@4861a4`，结果与 Go 全部一致。这里只执行已生成候选之后的过滤函数，network-mode getter 为明确替身；不把这 300 次算作完整候选生成、排序或驱动验证。

X300 Pro 早期下楼的 5G 未入选仍可由原厂逻辑重现：20:59:46 当前 RSSI=−75，楼下 5G 原始 RCPI=102 → −59 dBm，BSTM 入候选减 10 得 −69，再减 difference=8 得 −77，低于当前 −75，被过滤。楼下 2.4G 则能通过对应方向门限。本轮没有把这个原厂规则改成偏好 5G。

## 本轮结果

- 原始 ARM 回调/打包/重试/响应 19 个隔离场景通过；驱动路径和函数指纹已留证。300 次现场候选过滤回放一致。
- 已有 10 个结果任务、20 次向 AP 的发送；队列入队到 `command.transmit` 最大约 0.116 ms，未见 AC 队列吃掉 AP 2 秒等待窗口的证据。该数字不包含 AP 内部或空口延迟。
- 服务仍为 PID 694418、NRestarts=0。此次只增加离线核验脚本与报告，uacgo 执行代码和现网参数未改。
- 当前证据支持若干客户端可完成跨 AP/同 AP 引导，未证明所有客户端在所有位置和长期运行中都与原厂表现一致。X300 Pro 当时未及时到楼下 5G，已有可复现的原厂筛选原因；缺少该时刻的空口 BTM 请求/响应，不能进一步断言手机是否拒绝、忽略或未收到某次建议。
