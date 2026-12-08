# 管理回调：Mesh 区域码、USB 与 base 可选字段

本批直接补同一条管理链，完成后集中运行相关定向 race；没有运行全量普通/race 测试，没有访问或改动现网。整体对齐目标仍未完成。

## Mesh 区域码 master

- 原 `apmngr_region_code_send@52ba70`、`is_support_region_code@529fc8`、区域码 packet producer 隔离执行 120 个场景，记录于 `native-management-region-evidence.json`。AP/CAP/model lookup、DB 写入、地址选择及最终提交为明确替身；不等于真实 AP 或整个服务运行。
- 管理121先完成 base → echo manager event → AP-log → LAG → telnet，再进入区域码。Go 原先在 base 前写 region，前级提交失败也会改 DB；现在将写入移入实际区域码阶段。
- cap65 的普通 AP 即使没有显式 Go override，也必须下发保留的 DB 区域码。Go 原先省略此包。
- 角色4/6/8读取当前 CAP；CAP 支持65时，按子 AP 型号/硬件/固件的 region_list 判断父区域码是否支持，支持写父值，不支持写0。父节点缺失返回失败；父节点不支持65保留传入值。
- **原厂细节：DB 写入和本次 packet 不同源。** `52bcac` 的分支延迟槽从源 AP 副本的 `sp+0x8a1` 读取 byte，随后交给 sender。本次98仍是旧子区域码；下一次 master 才读到新 DB 字节。工具刻意用 source3 / input9 / parent7 区分三者，避免“看起来合理”的实现把它们合并。
- 独立解析/保留 private97 的区域表，随 APDB 报告缓存保存并恢复；静态/协商 JSON 的硬件 region_list 也保留。RRST 行里的 Regions 是另一种数据，不能替代它。型号查询失败/区域未命中按原判定返回不支持。
- 原 setter 只写 DB；master 父区域码选择不额外触发 editor 的 checksum/RF 逻辑。原协调器忽略 setter 失败返回，已另加4个原函数场景及 Go 持久化失败场景，保留内存写入和本次发送；SQLite线程本身不在此工具执行。Go checksum 改为读保留字节，不再被静态 override 遮住继承结果。

## USB 独立生产者

- 原 V6 `apmngr_usb_register_multilink_callbacks@5e6fb8`、`_usb_multilink_callback_usb_wtp_add@5e68f0`、`apmngr_usb_wtp_packet_send@62258c` 隔离执行16个场景，见 `native-management-optional-evidence.json`。
- 注册优先级123，位于 Mesh125和管理121之间；cap100、角色掩码15f0000；独立 d7、TLV2开关包。工具使用替身 USB DB 输入/状态、地址/提交，捕获原生产者的 TLV 结构，不声称执行了 USB serializer 或全局 bitmap DB。
- Go 已有显式 USB 选项改由独立 master producer 发送；从 base 移出。当前配置在锁内读到后直接入队，旧 RF batch 快照不能覆盖刚保存的 USB 值。
- USB live edit 独立提交且消费同一版本；不等待 ACK、不重放基础配置，不撤销 RF/WLAN generation，不设置其 checksum dirty。负 ACK 记诊断，不变的 poll 不重新发送；新 master 清掉 USB 版本重放。

## base 已表示字段

额外执行完整 V4 master/base/公共 element producer 和账号编码两组场景：05/3c/0c/17 → 端口 →44 →6f →a7 →可选a9 →a4。Go 修正这些字段的相对顺序；V6 的整机模式bc移至其后。补遗漏的 `bluetooth_enable` 备份字段、cap77/a7、继承/复制和界面往返；a7 开关位于四字节最高字节，不能编码成普通 bool32 的末字节。

## 验证与后续边界

原函数工具共138个场景（120区域码、16 USB、2 base）；Go 定向 race 覆盖型号缓存重启、parent snapshot/DB差异、前级提交失败、持有/拒绝 ACK、独立 USB 提交/编辑及已有管理链。首次 admin 编译纠正一处测试夹具类型；两个新测试纠正 echo 独立完成和 offline no-op 的夹具预期后，只重跑失败项及有新增实现变更的 USB 测试。已通过的 cweng 与其他管理测试未重跑。

本批不宣称以下部分已完成，继续属于原总目标：

1. **LED**：当前 base39 与原厂首次 echo38、live editor、计划 timer/系统时间回调的生产者仍不同，需要连同运行状态、sent 标志及 event6 下游一起补，不能只把39删掉。
2. **区域码 live editor**：递归子节点、`rdmngr_rf_region_code_linkage` 的 RF 默认/联动、提交失败及 checksum timer 分支还未补全。本批是 master 的独立路径。
3. **USB 全模块**：全局 bitmap 选择、原备份配置导入、mount/status 请求与生命周期尚未完整建模。本批只拆出既有显式选项的正确生产者；nil 仍按原 Go 的留空行为。
4. 全部可选默认字段、其他间接回调、legacy JSON checksum 后备及真实长时间驱动运行仍需继续核验。
