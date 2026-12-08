# V4 AP 同伴射频联动

本批只修改 AP 射频联动的离线实现，没有连接、部署、下发或重启现网 AC/AP。按用户要求，本轮收尾后暂停，不再开始后续核验。

## 原厂行为与修正

固定 V4 `usr/sbin/uac` SHA-256 为 `ddc30fd8aa14e206eaa119e403a4ada64584bef84020c825b8c579bfa4153c68`。普通 RF JCS 和 RRM 都调用未导出的 `0x6270b4` 联动入口；该入口获取同频段同伴、构造策略，再依次调用 `rdmngr_db_check_and_do_peer_radio_linked_modify@61a558`、84字节 RF setter、SQL 更新和回调。

已修正：

- RRST 的带宽 mask 是 APDB 位位置，不等于 RF 带宽枚举。V4 `rdmngr_db_check_fit_row_rrst_bandwidth@622808` 将 RF0/1/2 映射为 bit1/2/0；compliance 的逆映射为 bit0/1/2 → RF2/0/1。候选匹配与同伴带宽修正改用这些映射。
- 模式关系只检测差异、置修改标志，没有把源射频模式复制给同伴。`equal` 信道关系同样只检测差异，不直接改写同伴信道。Go 的 V4 路径保留这些原厂行为；V6 原路径未由此重写。
- 互斥信道选择耗尽时保留旧信道，继续带宽处理，不再返回全局错误、撤销本次编辑。带宽 compliance 即使旧信道仍合法也会执行；旧宽度不在 mask 中时选最高有效 mask 位，再转回 RF 枚举。空 mask 或无效宽度枚举保留原值。
- 原厂修改标志可以在记录字节不变时仍要求更新和发送，例如模式或 equal 信道不同。本批添加一次性的同伴写入意图，成功配置事务消费它，清除旧 RF 提交标记并唤醒该生产者；后续普通保存不重复执行。拒绝/失败的配置事务不发布意图。RRM 计划也保留值未变但需要提交的同伴，并按 RRM 自身版本选择策略。
- 关闭中的同伴只更新 DB/回调，不额外发 OFF。V4 同伴列表按 `rdmngr_db_get_same_freq_type_peer_radio@61f818` 的频段过滤，避免向另一频段扩展联动。

## 局部执行与定向检查

`tools/audit_rrst_peer_submission.py` 生成 `docs/native-rrst-peer-submission-evidence.json`，共49个场景：

- 27个场景使用明确的策略单元替身，实际执行 `0x6270b4` 外层入口、同伴 mutator、compliance 信道选择和 RF DB setter。覆盖 equal/互斥/BW/信道耗尽、reinit/checksum/send1/send2 失败和关闭同伴。
- 22个 RRST 场景进一步实际执行策略构造、related-radio 计数、有序行匹配、pre-match、mask/channel/status/feature 检查和关系单元构造。型号查询提供一行原始 RRST 矩阵；包含合法/冲突/域外信道、不同/相同模式、重复字节写入和关闭同伴。

同频段 peer lookup、AP/model 查询、RRST 型号矩阵服务、索引/锁/libc、SQL 通知、RD callback 分发、reinit、checksum 和网络发送使用明确替身。`0x6270b4` 在原符号表没有名字，生成器的 `_bounded_v4_linked_modify` 是固定地址范围的审计标签，不是恢复出的原符号。入口、原始变换和写入确实执行；完整 AC 服务、驱动和 AP 没有执行。跨频段限制另以原始 lookup 汇编静态核对，没有在这份生成器中执行真实 lookup。

Go 对比49个场景的已表示 mode/BW/channel 与写入意图；RRST 场景通过实际 planner，直接单元场景比较 mutator。另以定向 race 检查验证重复意图仅消费一次、关闭同伴不产生 RF flight、跨频段不联动，以及受影响的既有 V6、普通 RF、RRM、OFF 入口。未运行全量或全量 race。

## 保留的核验边界

本批原始 trace 记录了每个同伴的 DB → SQL → callback2 → reinit → checksum → OFF/RD0 → ON/RD1，以及失败后已保存 DB 不回滚的行为。它没有把原 JCS/RRM 本射频生产者与真实 linked 入口串成完整组合执行；Go 仍先保存汇总配置，再由工作线程发送。源射频 checksum/reinit 提前失败、多个同伴及不同射频 ID 次序下的逐步 DB/摘要快照，仍未证明完全等价。

单行 RRST 矩阵也不证明所有多行、non-RRST、资源失败或型号缺失分支。没有新的真实 AP 长期运行证据，不据此宣称 AP 全部业务完全对齐。本轮收尾后按用户要求暂停。
