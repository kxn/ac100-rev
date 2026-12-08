# WLAN ADD 构造、启停字段与 NAS-ID

本批只做离线修改，未部署、重启或操作现网。

[原指令脚本](../tools/audit_wlan_add_worker.py)运行 V4 `_uac_wserv_packet_send_callback` 的 ADD 路径、原参数序列化函数及真实协议字节 writer。输入是原 SQL 行回调生成的记录。模型、能力、WPA3/MLO、绑定 VLAN、内存分配、报文容器和提交为显式替身；序列化在独立 VM 执行，容器的长度元数据由结果长度回填并再次要求原序列化返回成功。没有真实 AP、ACK 或驱动执行。

[96 个组合](wlan-add-worker-evidence.json)覆盖 cap63、cap32、Open/PSK/WPA2-WPA3、enable、WPA3 支持和 MLO 开关。Go [对应回归](../uacgo/admin/wlan_add_worker_test.go)比较每个命令边界、私有类型和完整 payload，修正了：

- Open 也使用 capability 选择：cap63 为 `94`，否则 cap32 为 `63`，否则 `09`。
- 旧 `09` 的 idle 对齐原厂 100，移除过去依据单一报文写死的 10000 和隐式 VLAN 1。
- `94` 保留 NAS-ID 的长度、内容和 enable 位；导入不再丢失原 SQL 的 `ssid_id`，且遵循 SQL 回调最多保留 127 字节并以 NUL 终止的边界。额外四个空/128字节/129字节/嵌入NUL输入由原行解析器和 worker 一起核对。
- cap63 的已配置停用服务仍构造 ADD，以 enable 0 下发并保留绑定；真正解绑才发送 DELETE。停用 ADD 仍有原厂 rate/MLO 后续命令。

非 cap63 的停用行仅证明底层 worker 被直接注入 ADD 时如何构造，不代表其 producer 会受理该请求。上层真实停用/解绑区别另以 loopback 队列核对。

两个额外原游标场景证明：按 radio/slot 顺序取待发工作；较早槽位在已构造 ADD 后再次修改时，游标回退执行 DELETE→ADD，再处理后面的槽位。全 AP 工作流、游标与队尾交接已在[后续核对](wlan-ap-stream-review-20261208.md)接入；本批逐包一致本身不能替代其调度证明。全能力/角色门禁、所有异常分支、其他认证类型及实际驱动长期运行仍未穷尽。

集成后 42 项相关 race 回归通过，包含上述 96 个逐字节组合；没有跑全量测试。后续 NAS-ID 导入边界及静态检查分别验证，不把交叉回归数量相加为覆盖率。
