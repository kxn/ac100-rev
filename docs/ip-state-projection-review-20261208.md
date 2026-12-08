# IP 白名单原生记录、编号队列与恢复核验（2026-12-08）

本批继续补原厂配置摘要的数据来源，接入 IP 表的原生编号、28字节 payload、动态编辑和恢复队列。发现的恢复/编码差异已修复。**运行时总提交仍是 JSON marker；完整 WLAN 记录与总摘要接入尚未完成。** 未部署、重启或写入现网。

## 实际修正

- 原 Go 导入丢弃 IP 表编号，统一把 relay/enable 当作宽松文本开关。原厂 `_ip_for_each_cb@5f6a30` 对 enable 严格比较 `on`，对 relay 取整数低8位。现在保留原编号和完整 relay 字节，例如 `257` 恢复为1，文本 `on` 的 relay 为0；`enable='1'` 恢复为关闭。
- 原生 IP 槽为32字节，offset0表示占用，真正参与摘要的是 `[4:32]` 的28字节：大端 ID4、地址对象20、relay1、enable1、padding2。**关闭但占用的行仍参与摘要**，collector 才按 enable==1 排除它。不能用下发列表或 IP 字符串直接生成原生摘要。
- 原厂 ID allocator 是 FIFO。删除的编号回到队尾；SQL 恢复先 cost 已占用 ID，再 fix 整理初始队列。已有 `0、3、31` 时下一次得到2，而不是最小空编号1。现在将剩余 FIFO 保存在 Go 配置中供运行时编辑使用，启动/配置恢复重新按已知编号执行 cost/fix，不照搬重启前的运行队列。
- HTTP 批量编辑保留已有编号和未变 payload，只有 enable 改变时保留其他原始字节，IP/relay 改变时构造完整 modify 输入；新行按 FIFO 分配。未提供元数据的旧客户端按地址对象匹配已有行。已知编号的输出按槽位顺序收集，不再由 SQL 行顺序或请求排序决定。
- 地址对象保留原厂选择的地址族。原厂文本只要含点就走 AF_INET，因此十六进制 IPv6 mapped 地址仍是 family2；不能一律用 `net.IP.To4()` 改成 family1。无效地址转换的边界见下文。

新增 [NativeIPState/NativeIPAllocator](../uacgo/admin/native_ip_state.go) 与 [IP 导入转换](../uacgo/admin/vendor_import_multicast.go)。SQL NULL、重复原生编号和越界编号在发布配置前拒绝。旧 Go 配置未保存编号时显式标记历史未知，不根据列表顺序猜编号；清空后继续编辑也不能凭空恢复同一进程内的 FIFO 历史。原始28字节不能确认的行，摘要投影返回错误。

## 原始执行证据

[隔离脚本](../tools/audit_ip_projection.py)实际执行13个原函数，包括 SQL callback、IP 地址解析原 PIC 前缀/本体、ID constructor/cost/fix/alloc/free、IP load/add/delete/modify/status 和名单 collector。constructor 的分配缓冲初始为非零，原指令自行初始化队列、bitmap 和 header；其 BAL 调用也加入精确白名单，未因只扫描 JAL 而漏审。PIC libc GOT 显式绑定到替身，原地址族判断和对象写入仍执行原指令。

每个快照继续进入已有原厂注册分发及 IP checksum/MD5 harness，禁用 RF/WLAN 贡献，形成 IP-only 原始 MD5。完整证据见 [native-ip-projection-evidence.json](native-ip-projection-evidence.json)：

| 范围 | 原指令场景 | Go 直接比较 |
|---|---:|---|
| SQL：3个槽、IPv4/IPv6、relay与enable组合 | 150 | 全部28字节、FIFO、collector、MD5 |
| SQL NULL：含被忽略的未知列 | 5 | 转换失败 |
| SQL ID越界 | 2 | 转换失败 |
| 地址边界 | 3 | 1个有效 family2 全记录比较；2个失败转换见下文 |
| 动态轨迹 | 4条、171步 | 每步占用、28字节、FIFO、collector与MD5 |

证据中保留335个原始快照，Go直接比较326个有效/动态快照。动态轨迹含64轮连续删除/增加、8次交错队列重建、满表失败、反复开关与完整修改。初始非零 padding 验证 status 保留原字节、完整 modify 输入替换为零；重复 status/modify 的原返回值1也记录在证据中。被删除行的残留内存不参与摘要，Go不声称未占用槽的整32字节物理内存相同。

锁、SQLite 行枚举、内存分配和 libc/inet_pton 是明确替身；没有运行真实 SQL writer、整机启动、并发 worker、packet sender、驱动或 AP。collector 的顺序/地址族/relay直接比较后再进入 Go private74构造，原厂最终 packet assembler 未在此脚本执行。constructor 正常成功路径与编辑场景已执行，分配失败及任意 DB 损坏组合不在本批证明范围内。

## 接入验证与边界

[回归](../uacgo/admin/native_ip_state_test.go)除逐快照比较外，还走真实 HTTP 编辑、配置恢复和 `New` 启动恢复。编辑/排序保留身份，删除 ID 入队尾，配置恢复/重启重新整理 FIFO；落盘失败不会消耗 ID 或修改原记录。[完整合成加密备份](../uacgo/admin/vendor_import_multicast_test.go)验证 SQL 行顺序与 ID 顺序不同、严格开关/整数解析、disabled 行占用，以及重复/越界/NULL 导入失败。

原 SQL callback 忽略地址转换函数的失败返回，因而会加载 family0 的无效地址对象。证据包含无效文本和带点 IPv6 mapped 文本；Go产品验证拒绝这些行，没有把它们错误转成可用 IPv4，也没有声称异常中间状态等价。原厂允许重复地址等非产品输入的全部行为同样未在本批接入。

Go批量列表接口选定的原生原语序列是：按旧槽号删除未匹配行、保留/编辑已有行、按请求顺序增加新行。它不是原 JCS 所有请求顺序与部分成功事务的模拟；Go仍使用原子保存。IP-only MD5通过不能证明总配置 callback 汇总或运行提交已完成。

后续仍需核对完整 WLAN 记录/绑定输入、初始空名单与运行时删除到空名单的发送门禁、异常 recipient/发送回调，以及总摘要切换后的重连/主备/长期运行。现有运行 marker 不因本批改为原生摘要。

本批全量普通/race 各881个顶层用例通过，含子用例1329项、2跳过、16包；151个合同中的604个具名测试逐项匹配两份通过日志。固件指纹、271个生产 Go 文件索引、`go vet` 与纯 Go 构建通过；HTTP恢复的补充断言另作普通/race针对验证。
