# 白名单 master 回调与组播速率缓存

继续使用固定 SHA256 的 V4 `firmware/usr/sbin/uac` 离线核验，没有访问或
重启现网。上一批遗留的这两条具体路径已补齐；不是整个项目完成结论。

`_uac_wserv_ap_enter_run@5e76c0` 在接受 WLAN worker 后依次调用
parameter70、parameter72、switch71、switch73、white-list74。
原 user worker 的 continuation 排到 FIFO 尾部，因此这些包要在后续 WLAN
之前，而不能等所有 WLAN 完成后才发送74。Go master 路径现在保持这个
顺序，matching checksum 也重放，但不制造 ADD。初始空名单仍不发74。

`_uac_wserv_send_igmp_white_list_to_all_ap_cb@5d5ff8` 只检查同步提交返回值，
随后更新 checksum、启动 timer；没有 ACK 后业务重试或回滚回调。
Go 将在线事件的消费点移到提交成功，真实 transport completion 单独更新
状态，观察超时不再判失败，负 ACK 不重新制造同一业务事件，也不挡住
checksum timer 或 WLAN。队列拒绝保留未提交事件；Go 框架之后可能轮询
重试，这不等同于已证明原 sender 的全部资源失败策略。

`rdmngr_set_multi_rate@613ae8` 实际只写两字节缓存。
`rdmngr_packet_create@614988` 的 capability43 分支读它们来投影报文：
11a 用5G缓存，11b/g用2G缓存，编码为 `(byte & 127) << 1`。
若基础表中没有该值，则追加，并从支持表移除；若已经是基础速率，不做
移除。它不修改速率数据库。Go 在实际 RF/速率包构造路径加入这层投影，
不把缓存并进 rate DB、MD5 或速率配置身份；改变全局组播设置不能自行
触发 RF 重建。

`tools/audit_multicast_rate_cache.py` 执行原 setter、完整 RF builder 和实际
rate getters，64条输入含4个布局（满基础表在内）、4组缓存、高位/截断、
cap43开关及两个频段；每次确认原 rate_cfg 字节不变。结果存入
`multicast-rate-cache-evidence.json`，Go 逐字节比较0a/2b与72字节MD5记录。
AP/model/capability与packet终端为替代，没有执行网络、驱动或固件线程。

本批集中 race 验证中23个相关测试通过；新对照测试的数量断言最初误写
128（实际64），更正后单独跑该测试，64条payload/MD5均匹配。没有重跑
全量。新增集成场景覆盖74负ACK后WLAN继续、matching master重放而无ADD、
观察超时后的真实ACK。已有在线空名单、旧ACK/新epoch、收件人mask场景
同时通过。

未提交事件丢中间collector状态的问题已在
[事件FIFO续核](multicast-event-fifo-review-20261208.md) 中修正。仍待核对
原厂组/成员链表顺序与同步调用时序、完整通用sender的ACK/重传/资源失败
调度、部分native checksum来源与timer wheel相位，以及所有驱动和长期
硬件交错。
