# WLAN 续发让出与射频开关回调

本批仅离线修改、执行固定原厂函数和 loopback 验证，未部署或操作现网。

[通用发送器证据](native-ack-queue-evidence.json)新增4个 return3 场景。原完整 ACK 分派、初始 user-packet 入口和真实链表函数执行：回调返回3后移除当前续发节点，重投 manager 事件，让已有控制请求先发；随后重新调用生产者、生成报文组。初始 manager create/add/enqueue 为显式替身，重投递由脚本在既有会话队列排空后派发；没有执行完整并发事件循环。

[RD/WLAN 证据](wlan-radio-checksum-callback-evidence.json)执行原 enable、disable、RRM-end 和 checksum 协调器、原 worker/状态辅助函数、timer wrapper，覆盖 waiting 为0/1的6个输入。确认 disable 清 RD 待发矩阵为0x20；checksum callback 设置 last_send，worker先返回3清该位，下轮空回调才发IGMP并处理timer。foreach为空终端替身，不能据此证明其完整绑定遍历、ADD构造或driver执行；这些沿用独立生产者证据与源码核对。

`_uac_rdmngr_jcs_modify@62978c` 的静态入口显示：OFF/完整ON成功入队后立即调用 RD callback；没有等 AP ACK。Go已经接上同阶段的回调：

- OFF 清除该射频尚未构造的 WLAN 待发工作，保留逻辑绑定和已经构造的不可变报文组。
- ON 对当前已绑定服务发布 ADD；last_send 使生产者让出一次。射频负 ACK 不能撤销已接受的数据库回调。
- 晚到ON回调仍检查当前RD启用状态，不会越过更新的OFF状态重新发ADD。
- 不再在射频 ACK 后重复失效已由回调重建的服务，避免再次制造 ADD。
- 空组且 again=true 在传输层表示原 return3；普通非空续发继续保留原位置，已有负 ACK 诊断跨重投递保留。

新增交错验证阻塞一台 loopback AP 的 WLAN ACK，在另一个射频上提交 OFF，检查其未构造ADD立即消失；再提交ON且返回负ACK，检查绑定ADD仍完整下发。另核对4个原始return3发送轨迹和原有射频重启/重新启用场景。未跑全量测试。

RRM还存在明确缺口：`rrm_set_to_all_ap` 先经 `rrm_ap_is_rrm_set(...,0)` 设置AP is_rrm，再提交 RF修改，最后 `rrm_ap_is_rrm_set(...,1)` 在该AP最后一个有效radio处理完成后清位并调用 RD callback6。Go任务进入applying发生在RF真正提交之前，不能在该时刻冒充原厂结束回调。后续[RF 提交追加核验](rrm-rf-submission-review-20261208.md)已经接入所选 V4 下发路径，按实际提交阶段设置/清除该位和调用结束回调；仍未用任务进入applying冒充该事件。通用发送失败、真实重传/资源失败、完整manager线程交错和驱动长期行为也未宣称等价。
