# RF 主控入口、在线编辑与操作状态分离

本批只修改离线代码、执行原厂固定函数并用 loopback AP 验证；未启动、部署或操作现网 AC/AP。

## 入口差异及修复

原厂 `rdmngr_multilink_callback_rdmngr_add@616a80` 在 checksum_changed 为真时，对每个有效 RF 调用一次 sender；为假时只设置本地 RF 操作状态。它既不调用 `update_reinit_state`，也不派发 JCS 在线编辑对应的 RD callback0/1。此前 Go 把主控重新分发与在线编辑合到同一 RF 生产器，完整配置会额外发送 OFF，再发送 ON并触发 WLAN 重建回调。

现在实际 OnMasterChecksum → OnMaster 路径建立独立 RF 主控事件：AX 默认值阶段完成后，冻结 RF/速率参数，按物理编号递增提交一次当时的操作；匹配摘要只初始化本地 RF 状态。WLAN 使用自己的后续主控路径，不借 RF master 制造 RD on/off 回调、站点释放或新的 checksum timer。WLAN 有待完成操作时，也不能阻止 RF 模块独立执行匹配状态初始化。

主控事件与后来的配置编辑分开保留。延迟执行时，先提交主控快照，再由在线编辑处理新配置；在线编辑永久取代该快照的缓存身份，参数改回旧值也不能被旧回执吞掉。OnMaster 唤醒与后续 resync 交错时，已接受的同一事件不重复入队，回执元数据跟随最终有效批次。RRM 的新提交同样取代旧 RF 回执，不能被同字节的旧 master ACK 确认。

主控完整 ON 已包含选定的 rate 参数；Go 不再在其后另造一次独立 rate 下发，或因 RF 失败诊断在30秒后制造 rate 重试。真正修改 rate DB 后，版本不同，仍保留对应生产器。仅有稀疏 legacy RF 信息、无法构造完整请求时，保留既有兼容投影，不能据此称作完整原生记录已获得。

## RF 操作状态

原厂 `init_all_radio_op@61e500` 和 `update_radio_op@61e854` 使用 RF DB 的 reinit/+4c 与 operation/+4e：

- enabled 且 op3 转为待发送 ON1；disabled 且 op4 转为待发送 OFF2。
- 成功提交 ON1 后清 reinit、置 op4；提交 OFF2 后，无 reinit 则置 op3，有 reinit 则置 op1。
- 发送提交失败不执行上述完成推进；没有接收者在操作初始化前成功返回。
- packet builder 只接受 op1/2；已经完成的 op3/4不能被任意 master 重放强行转成 JCS 重启。
- Join 的 `init_state@619dd0` 重置 operation 为3/4，但不清除已有 reinit byte。操作状态属于 RF DB；单纯连接清理不删除该历史，AP 删除则清理。

Go 新增内存中的 RF 操作状态，与持久配置和物理 ACK 分开，普通完整 RF 编辑与 RRM 也在队列接受处推进相同状态。主控 sender 沿用原角色 mask `0x15f0000`，排除角色5/7时不改其操作字节，也不伪装成命令 ACK。

## 实际原指令证据

[新脚本](../tools/audit_radio_master_operation.py)执行原 master、RF DB get/set、init/reinit 与完整 RF sender；记录[64个 sender 组合、32个 master 组合、4个 Join 状态组合](radio-master-operation-evidence.json)，包含启停、op1..4、reinit、无接收者和发送提交失败，保留原函数指纹。[Go 用例](../uacgo/admin/radio_master_test.go)直接比较 reinit/op 的最终字节。

完整 ON 的 RF packet serializer 在这份新 oracle 中是**明确终端替身**：按已核对的原函数入口接受 op1/2并记录，不将该替身说成原序列化或驱动执行。实际完整 ON 中的速率/高级参数沿用[独立原指令证据](native-rate-projection-evidence.json)和现有 wire 回归。AX/model/AP 查询、地址选择、packet buffer、最终 send 与锁也为明确替身；未审阅 callee 会 trap。地址替身检查真实 master/role mask/零能力计数参数，未执行地址管理器的所有存储和网络异常分支。

## 同批回调边界修复及验证

在相关回归中发现：配置 writer 若保存来自 `snapshot()` 的对象，实时 `m.config` 会继承旧 worker 的 dispatch generation。之后正常的 native multicast DB callback 直接读实时配置，却被新增的旧快照门禁拒绝。现在发布实时配置时清除这两个只属于工作快照的内部字段；外部已获取的旧工作快照仍保留代号并被正确拒绝。实际组播变更在 ACK 前消费事件、安排 timer 的既有验证已恢复通过。

相关 race 集合覆盖主控、模式切换、普通/RRM RF、WLAN/组播、AX、原生 wire、初始化和回执交错；新增主控/状态用例以及上述失败回调修复后的受影响集合通过。首轮新增文件编译时清除了未使用 import；首次相关集合只暴露上述实时配置代号问题，修复后只重验新路径及失败回调，没有跑全量测试或重跑未修改的全部固件向量。

剩余包括完整原厂事件/manager线程调度、普通 rate 编辑及全部联动生产器、全部 recipient/paired-RE 与资源错误、未知来源的 legacy-json，以及真实驱动与长期 Mesh/漫游状态。该批修复减少初始下发与重连的实际差异，不构成全项目完全对齐证明。
