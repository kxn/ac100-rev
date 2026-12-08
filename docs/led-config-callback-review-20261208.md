# AP 无线联动、定时器与在线配置编辑

本批离线修改；没有连接或重启现网 AC/AP，没有启动第二个 AC。后续范围按用户要求收紧为 AP 无线、漫游、Mesh、配置下发和长期运行；USB 等外围功能退出当前优先队列。

## 已修复的实际路径

- private38 首次心跳触发 private39 初始化，而非每次主 AC 配置回放都下发 LED。配置值、运行状态、已初始化标志分开；首次发送失败仍写初始化状态，普通动作发送失败不写运行状态，符合原厂不同分支。
- 定时开关是两个独立的星期／时分秒端点。保留跨星期、相同端点、恰好到点向下一周期滚动的行为。定时到期发送失败也重排；备用状态不擅自取消旧定时器。回调被其他配置操作阻塞后使用实际执行时刻计算，不使用 Go timer channel 中旧的触发时刻。
- DATA_CHECK 保留 AP manager 的运行状态与定时器；实际 Run0 清理状态／定时器。主转备只清初始化标志。校时回调按原厂遍历条件重新计算。
- LED/Wi-Fi 联动的 event6 同步释放客户端 DB，并推进 PMK 和统计回调；不额外发送 Delete Station，不重置 AP 会话。系统时钟回拨后，当前会话中时间戳较晚的客户端仍被释放。关联入口及绕过普通接入判定的 PMK／客户端更新路径都检查关闭状态。
- 在线配置编辑使用原厂 flag1 配置包，而非整个切主流程。配置包之后提交 echo-interval 事件，两项均被接收后才提交配置 DB、联动通知和定时计划；不等待 AP ACK。
- 连续编辑在 Manager 锁内依次提交不可变 FIFO 项；不合并成最后一次保存。旧快照在实际提交时读取当前配置 DB，防止覆盖新配置。
- 保存的请求值与原厂实际配置 DB 分开。首次发布前保存旧 DB，提交失败保留旧块，提交成功写新块；重新启动和真正切主读取实际块。后续 AP 拒绝不回滚已提交状态。DB 二次持久化失败记录事件，保留已接受的内存写，符合原厂先改内存再异步 SQL 的边界；不声称消除了全部掉电窗口。
- legacy private3d 的 username/password 与 privatea9 的 account_username/account_password 独立，导入、编辑、Configure 和保密输出均保留区别。空 Web 密码仍使用原厂算法编码，不拿旧账号密码填充。

## 原厂证据与边界

固定 V4 `usr/sbin/uac` SHA-256 为 `ddc30fd8aa14e206eaa119e403a4ada64584bef84020c825b8c579bfa4153c68`。

- `tools/audit_led_paths.py` / `docs/native-led-evidence.json`：47 个原始 MIPS 场景，涵盖 echo/action、时间计算、到期重排、校时、Run0、主转备、配置编辑时 LED 分支。实际执行 wstation 初始化及 event6 接收者、按 radio 释放的遍历；客户端行释放是替身。
- `tools/audit_ap_configuration_edit.py` / `docs/native-ap-config-edit-evidence.json`：13 个原始 flag1 生产者场景，含角色5、能力79、配置发送失败、心跳事件提交失败和空 Web 密码。原始 base／element／密码函数运行；记录序列化输入，没有执行 AP 或驱动。
- 源码核对：`apmngr_ap_cfg_edit@53192c`、`apmngr_db_is_pack_cfg_changed@5414cc`、`_apmngr_pkt_element_encap@555818`、`apmngr_pkt_config_update_request_pkt_send@5590c0`。配置发送成功后的 `_apmngr_pkt_set_arg_timer` 属于 base 生产者，不能遗漏。
- 20 个直接调用 `apmngr_callback_register@52aaec` 的注册者已核对 descriptor 清零和 event6 槽位；该扫描只在 wstation 看见有效接收者。它不排除所有间接注册，不代表执行过所有模块的初始化。

地址查找、解码结果、时钟、分配、锁、网络提交、定时服务、SQL 入队等为明确替身。LED 场景中的配置比较／base sender 也有替身；独立 flag1 场景补充生产者证据，但不构成整个配置编辑器或真实驱动等价证明。Go 的系统校时检测和旧窗口计划支持属于宿主适配。

## 有限验证

只运行受影响的定向 Go race 检查、原始函数场景和静态检查。新增边界覆盖连续两次编辑、首个迟到拒绝、旧快照晚到、发送失败后的持久化与切主，以及两套账号字段。已通过的检查不重复跑全量。

使用磁盘上保存的 `cutover-20261207-204354/config.bin` 在 `/tmp` 再转换：4 个 AP、8 个 radio、7 个服务、19 个客户端名称、2 个 review warning。未从现网重新下载，也未替换运行数据。

## 当前优先剩余项

不能据此宣称 AP 功能已完全对齐。继续集中检查影响无线运行的路径：

1. 配置编辑的其他通知／消费者，包括 event11、event13 的接收链，以及批量／继承编辑的失败继续规则。
2. 区域编辑触发 RF 继承和子 Mesh 节点递归的链路；本批没有覆盖。
3. 漫游和 Mesh 的间接回调、驱动通知、长时间老化及主备切换交错，继续按原厂注册入口反查。
4. 已知旧 JSON 校验摘要后备路径、尚未表示的原始配置哨兵值和真实 AP 长时运行证据。定向测试和函数执行结果不能替代它们。
