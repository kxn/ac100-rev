# RRM RF 提交、AP 标志与 WLAN 结束回调

本批仅离线修改、执行固定原厂函数和 loopback 验证，未部署或操作现网。

[原厂执行证据](rrm-rf-submission-evidence.json)由[脚本](../tools/audit_rrm_rf_submission.py)运行完整 `rrm_set_to_all_ap`、`rrm_ap_is_rrm_set` 和 `apmngr_db_ap_is_rrm_set`。14个所选组 mask／RF producer返回值场景确认：2G、5G1、5G2的顺序由原迭代器决定；2G入口置 is_rrm，最后有效组清位后调用 RD callback6；RF producer返回失败不会截断协调器。特意使用3、1、2的物理RF编号，避免把组顺序误认成编号顺序。

原RF修改函数在此脚本中是显式终端替身，记录提交时的原DB位并返回指定结果；RF报文序列化、实际RF DB修改、服务callback、收发、ACK和driver没有在这份oracle中执行。分配、锁、功率量化和结果同步也是替身，未审阅调用会trap。RF OFF／ON与WLAN callback的内部阶段另依据已固定源码与已有独立证据核对，不把这个oracle说成完整控制器执行。

Go 修正如下：

- 所选V4任务的RF应用走独立提交器，同AP相关RF按原组序发布OFF／完整ON及RD callback，全部入队后清 is_rrm、调用WLAN结束checksum回调；不再逐RF等ACK后才推进下一RF。
- AP的 is_rrm 与业务任务 preparing／collecting／applying 分开。5GHz组不会在入口擅自改写既有位，空组不制造结束回调；重连后的AP不会继承旧连接的位。
- `apmngr_checksum_update(...,0)`只更新期望DB，不发priv41。新任务保留提交前的不可变来源，逐RF推进期望值，最终由WLAN空回调安排timer；所有目标提交后释放这份旧配置，失败或被覆盖时也清理。
- 实际ACK分别记录OFF与ON的结果，OFF被拒绝不能被后来的ON成功掩盖。负响应不制造恢复ON／整批业务重试，也不能取消其他AP尚未交付的producer；配置或连接已更换时才撤销旧待交付事件。
- 提交身份、连接时间和主控generation共同约束晚到完成；等待方取消不撤销已经接受的RRM计划。
- 任务完成检查包括实际提交的RF，采用与配置commit相同的服务策略视图，来源元数据不能制造3分钟后的假超时恢复。RRM任务诊断失败与native提交推进分别处理。

[针对性测试](../uacgo/admin/rrm_apply_test.go)对照7种原组序，阻塞首个RF ACK，确认其他RF与结束回调已经提交；同时覆盖实际负ACK、其他AP继续提交、连接／master变更、原生checksum无立即marker而由timer发送、任务状态与DB位分离、完成视图一致。原WLAN／RRM checksum测试改为明确设置原DB位，保留独立RF显式send=1与组播timer的测试含义；未使用任务状态冒充该位。相关race验证通过，没有跑全量测试。

仍未穷尽：原RF DB setter及联动递归的全部组合、所有资源失败与网络发送失败、共同信道分支、跨AP原始线程调度及驱动长期状态。来源字节缺失时既有显式legacy-json过渡仍存在；恢复后的持久任务只有当前DB来源，不能声称重建了原重启前每个中间来源。这一批不构成全项目完全对齐的结论。
