# WLAN 全 AP 待发流与回调交接

本批只做离线核对、loopback 验证和代码修改，未部署或操作现网。

[原 ADD worker](wlan-add-worker-evidence.json)的两个 cursor 场景给出 radio/slot 升序，以及较早槽位在已构造 ADD 后再修改时的 DELETE→ADD 回退。[后续事件脚本](../tools/audit_wlan_stream_schedule.py)执行 `cw_ac_data_manager_user_packet_event_process` 的 `58b720` 块，并运行真实 PLT、list init/insert-last/size；三个输入均证明已有控制节点排在 type3 后续事件之前。[执行结果](wlan-stream-schedule-evidence.json)只覆盖该选定块，分配和 memset 是替身，未执行完整通用入口、ACK/重传或真实驱动。

Go [工作流](../uacgo/admin/wlan_packets.go)改为每 AP 共用一个 session-owned 发送器。[批量准备](../uacgo/admin/wlan_batch.go)先验证、分配并持久化所有服务/射频的发送意图；匿名删除也一次发布。发送器每次读取当前矩阵中的最小待发槽，允许较早槽位重置游标。成功回执按槽保存，后一个槽位失败不能把之前已确认的槽位回滚，未发送槽位也不能被确认。后续核验纠正了续发顺序：初始续发节点在等待 ACK 前已入队；恢复时在该节点前插入下一组包，节点保留位置。已在初始节点前的控制仍先运行，但等待 ACK 期间才到来的控制不能超越它，见[完整 ACK 分派执行证据](native-ack-queue-evidence.json)；组内仍是 Go 原有的逐包等待 ACK，不能据此声称整个原传输执行器已等价。

完整原生摘要来源可用时，空 WLAN 回调直接处理原有 MD5 flag 与定时器，不等待后续漫游、上报或其他运行策略。已真正 ACK 的相同 payload 可以结算后来的纯运行期元数据，无需再次发包。观察方的等待窗口结束不再制造一个发送失败，实际 ticket 回调继续处理 ACK/错误。来源缺失时保留明确的延后/JSON 过渡，**这一分支的时序不能称为完整 native**。

matching-checksum 初始化也区分停用服务：原 type-init 不给停用行写 last-ADD，Go 保留 cap63 的已配置绑定但不重放 ADD/DELETE。批量准备、真正发送和提交的异常仍须受连接和主控状态约束。

[针对性回归](../uacgo/admin/wlan_stream_test.go)覆盖原游标向量、较早槽位变更、后槽拒绝、观察取消、初始既有控制及等待 ACK 期间后到控制的顺序、运行策略失败与原生 timer、matching-master 停用绑定及晚到 marker ACK。相关验证按新代码或实际失败范围推进；最后一组 38 项相关 race 回归通过，没有跑全量，交叉组数量不能相加为覆盖率。

仍需核对完整 IGMP 尾部、完整通用执行器的 ACK/重传/资源失败行为、各类回调/角色/能力及全部并发入口。未知原始摘要字节、500ms 轮相位和实际 AP 驱动/长期运行也仍未证明。本批不构成全项目完全对齐的结论。
