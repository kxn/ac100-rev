# WLAN/IGMP 独立生产者与排空回调

参考 V4 `firmware/usr/sbin/uac`，SHA256
`ddc30fd8aa14e206eaa119e403a4ada64584bef84020c825b8c579bfa4153c68`。
本批直接反查实际反汇编和已导出的反编译，并以 loopback AP 验证 Go
生产路径；函数身份及实现入口记录在行为合约
`v4-wlan-multicast-independent-producers`。没有执行完整原生 IGMP/驱动环境。

本批修正：

- `_uac_wserv_packet_send_callback@5de2ac` 的排空分支分别调用
  snooping/query switch helper，然后处理 MD5 timer。
  `71/73` 不再混进每个 WLAN ADD 的依赖包。
- `wserv_db_for_each_entry_bind_ap@5f356c` 和 collector `5d7b64`
  决定列表：按 radio/slot 排序、禁用 RD 排除、cap63 保留停用服务。
  使用逻辑绑定和记录中的开关字节，保留关状态，空列表也发送。
- `5de0c4/5ddf30` 使用 master、cap43、role mask `0x15f0000`
  选收件人；两个包独立入队。一个负 ACK 不阻断另一个包或 WLAN。
  排空时启动 checksum timer 不等待这两个 ACK。
- enter-RUN `5e76c0` 的参数/开关 helper 不依赖 checksum-changed 参数。
  Go 在接受首个 WLAN worker 后排入这些控制包；continuation 让出 FIFO，
  matching master 无 ADD 时仍发送参数和开关。
- 全局 `70/72` 与保留的 V6 `c9` 从 ADD 拆到独立生产者。
  `uac_wservice_init@5e01a0` 的 `apmng_wserv.igmp_settings` 全局源与 SQL
  WLAN 行分别恢复。V4 `5e7f58` 按 AP 射频数发送完整速率列表，参数取低
  byte；query interval 保留 ushort。旧文件中的全局副本冲突会明确记录
  来源未解决，不能靠不同 WLAN 最后一次 ADD 随机覆盖 AP。
- global JCS `5d62dc` 与 DB fanout `5f53b4` 的字段传播更新所有服务记录，
  保留每 WLAN snooping/query。其身份变化不再触发 WLAN 重建和站点重置。
  在线参数回调在发送接受后更新 checksum/timer，不等 ACK；RRM 暂停普通
  batch 时也执行。旧服务编辑/API 的显式全局修改写入独立全局源，普通
  SSID 修改不能拿 SQL 旧字段覆盖 UCI。

验证为这批定向场景与此前相关 worker/master 交错场景；没有运行全量。
新增五个测试覆盖 collector/zero count、master/worker 次序和负 ACK、
扣住 switch ACK 的 timer、独立 UCI 来源/DB 传播/旧编辑入口、在线 query
回调不等 ACK。最终结果见本地 `wlan-multicast-final-race.jsonl`。

这不是完整对齐结论。白名单 `74` 的 master 队列时序和
`rdmngr_set_multi_rate` 的 RF 报文缓存路径已经在
[续批核验](multicast-master-rate-review-20261208.md) 中补齐；完整事件调度、
原生 sender 的 ACK/重传/资源失败执行器、未恢复的 checksum 源字节和长
时间硬件交错仍待续核。本批没有部署、重启或访问现网 AC/AP。
