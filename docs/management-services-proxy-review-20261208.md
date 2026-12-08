# AP 日志、telnet 与原生 proxy 生产者（2026-12-08）

本批离线修改源码、执行原厂隔离代码及loopback检查；没有启动、部署、重启或写入现网AC/AP。接续[管理主控/心跳复查](management-master-timer-review-20261208.md)，补入此前缺失的日志、telnet和proxy生产者。整体策略对齐仍未完成。

## 配置来源与主控链

原`apmngr_init`从`apmng_set.aplog_setting`恢复AP日志，从`diagnose.settings`恢复全局telnet，从AP配置表`telnet_status`恢复每台AP的本地配置位。原主控链为基础配置及echo事件→AP-log→LAG→telnet→region→独立proxy任务。Go已在对应位置补入29/60日志和69/9f telnet；按各sender的立即返回值继续/短路，AP迟到ACK只写诊断。

日志原setter在关闭AC日志时将等级置4；关闭远程日志时将目的地址清零、远程等级置4、间隔置20。现在配置恢复、编辑及发送都使用这些有效值，不会在重新启用时凭空恢复旧目的地址。启用时等级0–7、间隔20–600，对应原Web门禁。未提供原配置的独立程序初值为开启、等级4、远程关闭；这项初值不是对任意缺失备份字段的恢复证明。

日志60原编解码实际是四个标志/等级字节、带地址族的IP、32位间隔，IPv4为13字节，IPv6为25字节。早期Go编码只有12字节且只支持IPv4，现已修正，解析也严格拒绝错误地址族、长度和尾随数据。证据执行原sender、公共地址转换及原serializer，不只验证Go自身往返。

原telnet主控在全局关闭时仍下发关闭命令，并忽略该低层sender的失败返回；全局开启时按AP本地位下发，立即发送失败才截断region。Go保留这两个不同分支。备份转换新增全局及本地位，`telnet_port=default`保留原启动DB的0，不误换成显式23；独立程序缺配置时选择23。

## 独立编辑、动作及回执

日志编辑只遍历符合role mask`0x15f0000`、master/在线、能力29的接收者发送60，不重放基础配置。telnet全局编辑先用旧端口遍历本地位为1的AP更新开关，再以新开关/新端口执行端口遍历；能力69和role/master条件仍独立。当前已有的AP工作单元读取最新全局DB，不能用编辑前快照把新值覆盖回去。新增API为`POST /api/ap-log-settings`、`POST /api/ap-telnet-settings`；`GET /api/management`返回两组有效值。

每AP动作的完整路径已反查到SQL消费者，不能根据中途写入的runtime字段猜最终表名：

1. `apmngr_ap_telnet_status_update@52c358`先调用`apmngr_db_entry_telnet_set@53b198`写内存DB206。
2. AP不在状态2/3或不是master时，本轮ID被标无效；内存位已改变，但不发送、不为它排队SQL。
3. 在线主控的直接telnet命令使用传入开关和全局端口，不以全局开关再次否决显式开启。任一sender立即失败会退出，前面的请求已受理也不取消，此次所有ID都尚未进入后续SQL循环。
4. 全部发送受理后，对仍有效的ID调用`apmngr_db_telnet_status_update@53c8f8`，写DB295并投递14号消息；消费者`_apmngr_db_sqlite_ap_telnet_update@544738`实际更新的是 **ApEntryCfg_table**。

Go因此对离线/失败动作保留内存位；对成功的在线动作在提交后持久化本地配置位，持久化不再触发第二次9f编辑广播。迟到拒绝不撤销这项DB更新。动作位跨CAP重连保留；独立进程重启只恢复持久配置，DB恢复和删除清理未持久化位。HDAP开启插入已知peer，关闭不扩展。开启/关闭动作分别使用`telnet`/`telnet-off`，返回提交状态，不冒充驱动已执行。

仅含telnet的AP配置行不再进入RF身份；在采集中的RRM不会因此拒绝动作、重放基础管理或撤销已受理射频工作。日志和全局telnet同样不改变无线派发generation，不制造41标志。失败诊断和已有独立摘要完成规则继续分离。

## Proxy 是75/a5及独立任务

原厂proxy主控门禁读取AP能力76，并有“AC支持84且AP支持84则跳过”的分支；不是Mesh能力44。生产者`apmngr_proxy_url_info_pkt_send@52ca08`构造`method=do/cloud_status.notify_proxy_url_info`，端口为字符串。启动DB来自`apmng_set.settings`的`sub_proxy_enable/sub_proxy_url_max_len/sub_proxy_uri/sub_proxy_protocol`及`ngx_proxy.main`的协议端口；原二进制最大长度/端口初值为1025/8118。

`tdcp_send_request_to_ap_by_id@511b40`只排队不可变JSON与逻辑AP编号；`tdcpSendTask@511158`出队后，经`_tdcp_send_pkt_to_ap@510c10`重新查当前AP DB及能力75、role/master/在线，发送a5。无结果通知的四字节头为`00 01 00 00`，value为0，不占用83模型查询/校时的事务序号。低层发送失败也不使这项已消耗主控任务变成轮询重试。

Go补入相同的独立FIFO，排队阶段保存原数字entry_id、不捕获旧CAP或用MAC代替编号；工作任务读取当前DB，替换连接以及删除后复用同一DB槽位的AP都可以成为接收者。它不等待前一个AP的ACK才能继续提交其他任务。Go能力84门禁读取Join实际公布的固定AC profile；该profile未开启84。proxy设置按原`apmngr_init`在进程启动时恢复，配置编辑不会立即改写运行中的proxy DB或虚构全局广播；下次启动读取新配置。AP字段为`ap_proxy`，不配置AC主机的nginx、路由、云连接或系统服务。

## 证据和检查

- [日志/telnet脚本](../tools/audit_management_services.py)及[48场景证据](native-management-services-evidence.json)：原日志DB setter/getter、sender、IP转换/serializer和telnet wrapper/sender/serializer执行，覆盖启停、两种地址族、无接收者和提交失败。primitive字节写入、DB/CAP查询、packet组装为明确替身。全局关闭的telnet对空地址集合仍可能创建packet，不代表有物理接收者。
- [proxy脚本](../tools/audit_proxy_notifications.py)及[12场景证据](native-proxy-notifications-evidence.json)：原主控门禁、proxy配置set/get、JSON生产者、入队wrapper、TDCP任务体、packet sender及a5 serializer执行。任务只处理一轮，在下次idle wait停止；队列链表、锁、JSON-C、libc、最终提交为替身。没有创建固件线程。JSON-C替身证明键值与字段顺序，不能证明原库的空白格式。
- [telnet动作脚本](../tools/audit_telnet_actions.py)及[24场景证据](native-telnet-actions-evidence.json)：原动作、内存setter、状态setter和SQL消费者均执行，实际捕获到`UPDATE ApEntryCfg_table ...`。状态0/2/3、master/standby、开关及立即提交失败逐项比对；发送器、SQL消息队列和最终SQL执行是替身。
- Go真实loopback核对原日志/telnet数据、管理链顺序、拒绝后继续/不重试、持有首AP ACK时第二AP两阶段提交、全局编辑不重放base/RF/摘要、旧快照读取当前全局值、proxy能力门禁/精确a5字段及事务独立性、出队后替换CAP、原动作的内存/SQL分支和HDAP后端失败。原JCS解析器/全局foreach未在本批VM中执行，其两阶段顺序来自直接源码核对；Go检查不是原JCS执行证明。
- 首轮admin定向race有57项顶层通过；capwap/cweng相关6项通过。细化动作的最终SQL语义后，14项相关顶层race通过；RRM中新增telnet配置行的定向race另通过；编号复用路径补齐后，4项proxy定向race通过。未运行全量普通或全量race。索引检查不替代行为证明。

此外，对本地留存的配置备份再次运行离线转换，得到4台AP、8射频、7无线服务；日志开启/等级4、远程关闭/20秒、全局telnet关闭/23与原备份一致。输出在临时目录，没有替换运行数据。

整体剩余范围包含管理base的全部可选元素来源/顺序、RFMode/USB/LED与计划、Mesh父子region与恢复分支、其他a5任务/响应入口、legacy JSON摘要后备，以及真正的长期硬件运行；本批不据此宣布完全等价。
