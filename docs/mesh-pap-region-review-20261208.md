# Mesh 实际上联与区域递归

上一批区域/RF联动继续反查发现：原厂 AP-manager 的 CAP 归属，与 Mesh DB 的实际 PAP 上联是两个字段。Go 引擎原来已经保存 PAP，但配置层区域遍历仍按 CAP 建树。这会在多跳、换上联或区域发送失败时改变递归/失败传播的顺序。本批修复该数据路径，没有访问或改变现网。

## 修复的行为

- `mesh_parent` 继续表示管理 CAP；AP 状态另提供 `mesh_pap`/`mesh_pap_known` 表示 Mesh DB 的物理上联。换 PAP 不改变角色、CAP、配置代次，不触发整批主 AC 重放。
- 区域回调在提交时读取引擎当前 Mesh DB 的一致快照，不等待 AP 库存轮询。仍校验 AP entry identity、连接和 CAP，避免用另一代身份的树更新当前 AP。
- 记录原生节点插入/换 PAP 的顺序。多个换接发生在两次配置遍历之间，或节点离开后又接回同一 PAP，都按最后追加顺序处理。仅更新速率/链路类型不改变顺序，普通已有 ID 的 Join 不重置 PAP。
- 原生子列表遍历不读取 RF DB。移除了配置层因为保留了 detached RF profile 而跳过实际 Mesh 节点的条件；真实 orphan 仍从树中排除。
- 查询树时只读取 orphan 事实，不抢先覆盖生命周期层的状态，保留随后 RF-freeze 回调需要观察的状态变化。
- 删除中间 RE、或 RE 更换 CAP 时，直接子节点在原有 CAP 按旧子列表顺序追加，不使用 Go map 的遍历顺序。
- 启动按原厂两个遍历阶段重建：AP 分组/成员顺序中的 CAP，随后其余条目。PAP 从 AP-manager CAP 初始化；known-aps 中上次遥测的 PAP 不作为持久管理归属恢复。

RF 继承的源仍是 CAP。实际 PAP 的变化不自动把 RF 继承源改成中间 RE；区域的物理树遍历与 RF 的归属源分别依据原厂消费者。普通 RF 修改、区域修改和自动优化组合的完整字段覆盖规则仍待进一步核验，本批没有凭拓扑结果改这套规则。

## 证据和验证

固定 V4 `usr/sbin/uac` SHA-256：`ddc30fd8aa14e206eaa119e403a4ada64584bef84020c825b8c579bfa4153c68`。

`tools/audit_mesh_topology.py` / `docs/native-mesh-topology-evidence.json` 隔离执行8组原始场景，共10次 existing-node add/update/Join-noop、2次删除，以及每步的原始递归遍历。实际原始指令决定 CAP/PAP 字段写入、相同上联不重排、换上联追加、删除后的子节点重新挂接及先序输出。列表、分配、锁、日志和容量是明确替身；输入条目是合成记录。没有执行完整报文 listener、SQL 后台、AP/驱动或现网服务。

指令锚点：`mesh_db_ap_entry_add@4b6d10`、`mesh_db_ap_entry_delete@4b7620`、`_mesh_db_foreach_add_child@4b6a84`。启动规则核对 `_mesh_ap_entry_init_from_ap_entry@4b8a2c` 和 `mesh_db_init@4bacb4`；报文输入字段核对 `_mesh_pkt_wtp_event_req_listen@4c2520`。启动/报文的额外锚点是静态核对，不计为完整入口的原始执行。

定向 race 检查覆盖：

- Go 配置层逐步比较8组原厂先序输出；引擎的 CAP/PAP 分离、连续换接、仅元数据上报、普通重连和中间 RE 删除。
- 通过 loopback UDP 输入真实 private76/sub7 报文，再直接调用区域遍历；不调用库存轮询，验证当前 PAP 立即可用、两次换接的顺序被保留、冻结 RF 不隐藏物理节点。
- 启动遗留 PAP 清理、分组顺序，以及既有本地 Mesh 开关恢复、RE 更换 CAP、CAP 转 RE 的受影响分支。

只运行这些定向检查，没有跑全量或全量 race。原始执行与 Go 测试是独立的有限证据；还没有真实多跳 AP、切换回传方式或长期运行的本批观测，也不能据此宣称全部 AP 动态路径完全对齐。
