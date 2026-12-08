# WLAN 逻辑解绑、同批复用与重启清理

后续已接入删除前摘要来源、独立生产者和Join期望摘要更新，见[WLAN发送回调复查](wlan-worker-checksum-review-20261208.md)。以下保留本批当时的边界。

本批未部署或操作现网。原先Go等配置marker ACK才释放逻辑槽位，满容量替换和复制迁移可能被拆成两批。本批将逻辑绑定与AP缓存清理的生命周期分开。

## 原厂证据

[脚本](../tools/audit_wlan_unbind_order.py)实际执行 `wserv_db_entry_disable@5eceec`、`wserv_db_rd_unbind@5efec0`、`wserv_db_rd_bind@5ef7f4` 和 `_wserv_db_do_evt@5ea720`。[12个组合](wlan-unbind-order-evidence.json)覆盖槽位1/4/16、在线/离线和发送回调成功/失败：

- 禁用后绑定仍在，满容量新绑定仍失败。
- 真正解绑先清used/service/VLAN，再调用事件分发器。在线发送回调看到的已经是空槽。
- 离线不调用发送回调，回调返回失败也不恢复已释放绑定。原函数返回后，新服务可立即占用该槽，期间没有投递任何AP ACK。

索引、hash/list快照、事件收集、分配、锁、VLAN hash和最终回调均有显式替身；这不是完整JCS、原发送worker、AP协议解析器或驱动执行。

## 生产修改

逻辑解绑在配置发布、启动恢复和WLAN生产前处理，禁用/排程关闭/RF关闭不再误当成解绑。未知型号无法确定自动频段时保留已有绑定，直到获得足够模型信息；明确删除、取消目标或变更具体槽位仍可解绑。

旧AP配置用持久化 `Owned[AP][slot][radio]` 表示，逻辑Assignment可以先删除。没有Assignment的Owned就是匿名删除意图，服务行即使已删除也不丢失；数据格式保持兼容。生产者先清理这些旧槽位，再发送新ADD，不等marker释放容量。ADD提交前记录ownership，防止AP已缓存新建、ACK被新配置取消时丢失后续删除意图。

临时删除回执按slot/radio记录，连接和master epoch变化后重建；旧revision ACK不能确认新工作。marker仅清理已经收到删除ACK、且没有新逻辑占用者的旧Owned，不能移除同槽新服务。连续1→3→4迁移可在一个marker前下发，并在结算时清理1和3。已删除服务也不再阻挡具体槽位验证或被WLAN复制重新带回。

## 验证与范围

[针对性回归](../uacgo/admin/wlan_unbind_test.go)覆盖原指令结论、单槽满容量的新服务排前、连续迁移、旧DELETE ACK、解绑落盘失败、离线配置发布/未知频段，以及ADD ACK前持久化与旧ACK隔离。既有迁移回归改为要求同批到达目标槽；服务删除回归验证删除行后重启仍会清理旧AP配置。

一次相关race运行有90项顶层测试通过，唯一失败为旧测试仍要求成功配置发布后保留旧逻辑槽位；修正该断言后，仅复验它及后续受影响的配置验证、复制和回执边界，共7项通过。未再重跑完整普通/race套件。构建、静态检查及证据索引结果另行记录在本批日志中，不用它们推断全项目等价。

## 必须继续核对的同链路时序

原厂 `_uac_wserv_jcs_del@5e3d74` 在禁用后调用 `_uac_wserv_update_aps_md5@5d7f18`，随后才 `wserv_db_entry_del`；该更新器先 `apmngr_checksum_update`，再设置发送worker的MD5类型。静态锚点已保留，完整延迟sender还未在本批执行。因此，**不能用最终删除后的配置摘要，直接推断原厂删除过程最终发出的摘要身份**，尤其是cap63保留关闭绑定的分支。该问题必须连同WLAN发送worker的pending合并、timer arm时点一起核对。

JSON摘要过渡、500ms定时轮相位、全部角色/能力producer门禁、SQLite/VLAN hash/分配失败及AP物理执行也仍未完全对齐。Go在解绑持久化失败时保留旧逻辑记录等待重试；原内存DB在不同通知失败下的行为不由本批宣称相同。
