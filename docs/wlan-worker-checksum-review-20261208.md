# WLAN发送回调的摘要来源与独立生产者

本批未部署或操作现网。修正的是数据库更新、发送回调和提交定时器之间的来源与触发关系，不是全项目已经完全对齐。

## 原指令执行

[脚本](../tools/audit_wlan_packet_worker.py)和[9个选定组合](wlan-packet-worker-evidence.json)执行原JCS删除协调器、`_uac_wserv_update_aps_md5`、`apmngr_checksum_update`、7412字节WLAN worker中的所选分支、pending状态helper、MD5 timer wrapper/DB函数及直接checksum sender：

- JCS先禁用，更新期望摘要，随后删除DB服务；空队列worker排入timer的是已保存的摘要，没有在这里重新从删除后的DB计算。
- 排队期间若又有checksum producer更新，worker使用新值；已排队timer仍保存其自身副本。
- RRM门禁抑制WLAN空队列重装，但仍清md5/waiting flag。旧timer可以继续到期，不能据此复活已经消费的新flag。
- RF `checksum_update(...,1)`直接发送，与上述WLAN门禁及原有timer独立。busy返回3时保留flag，下次drain才安排timer。
- DELETE低nibble2/3分别变为0x20/0x21，后者仍保留后续ADD；这里没有执行完整ADD构造分支。

JSON访问、服务DB变更、bitmap收集、lookup、锁、分配、OS timer、报文容器/组装、IGMP尾部发送和网络提交是显式替身。checksum贡献函数在本脚本用不同synthetic摘要标识计算时点；真实原生序列化/MD5有此前独立48向量，不把本脚本的synthetic值称为原厂配置摘要。没有实际AP、ACK、原worker线程或物理驱动运行。

## 运行修正

逻辑解绑持久化成功后、旧绑定尚可读取时保留删除前来源。DELETE提交成功后在等待ACK前更新期望DB，普通WLAN列表drain后才请求timer。服务行移除、标签变化或批次元数据变化不把它换成最终删除后的摘要；后续WLAN/RF/IP等生产者更新时替换它。来源完整时缓存计算结果并释放大配置副本；AP条目删除、Join或角色/有关能力变化不会继承不适用的旧来源。缺少删除前字节时明确退回既有JSON过渡，不能因为删除后DB来源完整就错误标成native。

具体AP绑定已是逻辑DB记录，直接使用其配置槽位参与摘要；移除过去为了两批迁移而排除未发送目标的过渡逻辑。来源完整的Join在库存初始化后即刷新控制器期望摘要，发生在后续master/checksum上报之前，同时保留旧timer自身的报文副本。原Join调用点0x556c24仅做静态核对，未执行完整原Join；来源缺失的Join会明确记录deferred。

WLAN待提交、RF/RRM直接提交和组播独立timer各自保留触发。组播不消费WLAN待提交，也不吞掉RF直接提交；旧timer到期不会覆盖RRM已消费flag的身份。RRM采集暂停普通reconcile时，已受理的全局组播变更仍走其独立发送入口，避免底层helper虽正确却被上层入口挡住。

## 验证与剩余范围

[回归](../uacgo/admin/checksum_source_test.go)覆盖ACK被扣住时的期望DB、删除服务行后的wire值、后续producer替换、缺历史字节、Join更新与旧timer共存、角色变化、RRM flag消费与旧timer交错、RF直接发送、独立组播重装以及采集阶段的总入口。相关WLAN/提交/组播race51项、RRM交错race34项、入口后续4项，以及最后Join/库存/来源相关race89项通过；各轮针对新改动及其影响，没有重跑完整套件，数量也不能相加当作独立覆盖率。

本批后续执行原ADD/DELETE producer的48种waiting/高低nibble组合，并接入[发送状态机](../uacgo/admin/wlan_packets.go)：未构造的ADD覆盖/取消，已构造后的删建合并，FIFO头读取最新配置，accepted工作跨观察超时继续，真实配置发布与主控重同步分别处理。matching-master按原RF/WLAN静态入口初始化状态，避免RF重发连带触发WLAN；槽位移动不会用旧DELETE完成来确认未发的新ADD。[针对性交错回归](../uacgo/admin/wlan_packets_test.go)覆盖这些情形；集成后的18项相关race回归通过；最后补上deferred DELETE构造时的槽位新占用者检查，5项针对性race回归通过，避免旧待发删除越过新绑定。未跑全量，交叉回归数量不能相加当作覆盖率。

ADD 构造及全 AP 游标/后续事件已分别在[ADD核对](wlan-add-construction-review-20261208.md)与[工作流核对](wlan-ap-stream-review-20261208.md)继续接入。仍需核对全部callback入口和异常分支、完整IGMP尾部、其他型号/AP驱动执行、500ms轮相位及所有缺失原始来源。JSON过渡特别是在线PSK栈字节仍在，不能声称所有AP/操作的摘要已完全原生化。数据库/队列/持久化失败的全部原厂语义及实机长期运行也尚未证明。
