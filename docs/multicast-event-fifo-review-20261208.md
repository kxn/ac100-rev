# 在线组播回调的事件保存和入口区分

参考固定 SHA256 的 V4 `uac`，直接核对 `5e6264` 的 collector/foreach、
`5d62dc` 的 `is_set_snp` 分支及相应 per-AP callback。本批只使用离线
固件、代码与 loopback AP；未访问或修改现网。

每次原厂在线白名单修改都会收集当时的列表、构造独立74包，再进入
`serv_packet_send`。Go 之前的每AP单一pending版本会吞掉未提交的中间
状态。现在白名单与全局参数共享FIFO，保留每次collector字节、原会话和
producer顺序。连续添加/清空/再添加、query257/白名单清空/snoop/query258
均按顺序提交，不能临发送时拿最新配置重建旧事件。

独立事件在主控制循环的configuration wake/tick处理，不再依赖普通AP
worker空闲。提交不等待ACK；队列拒绝保留未发送后缀，其他AP仍可继续，
同AP的后续live事件不能绕过前面的失败事件。连接替换与删除清理旧事件。
普通WLAN只处理自己的worker/tail，不能提前代发或消费live全局参数；
master入口仍无条件重放，不受较早live callback的applied签名抑制。

原 `global_set` 每次调用都会执行所选snoop/query回调，即使数值相同；
它也可能整体更新global DB字段却仅发送被选中的一类参数。组播页面现在
传递瞬时操作意图，后端据此选择producer并保留同值回调；请求意图在
存储前清除，配置验证拒绝把它放进服务记录。没有显式意图的旧API仍按
字段差异推导；批量配置接口与原厂单条CRUD的完整映射尚未证明。

核验同时确认原通用user sender在 `session+0xf8` 非空时把后续依赖包
入队，不能仅凭循环构造多包就改成并行发送。`ac_msg_handle@59270c`
在service-manager返回失败时可早于停止重传timer返回；这条路径仍需继续
连同具体response listener核对，不能据部分发送器控制流声称全部ACK异常
等价。

全局操作显式写DB时也会把保留的非1“false”字节规范成0，不能沿用只读
投影的“布尔语义相同则保留原byte”规则；其它服务的515/516开关byte仍
保留。操作意图场景同时覆盖了这个fanout路径及持久化拒绝。

相关组播回归和最终6个事件/操作意图场景race通过，没有运行全量。
原厂实际按组链表和组内成员链表遍历，并非简单按entry ID排序；现有
库存尚缺这部分历史顺序证据，本批没有声称已还原该顺序。

仍未完成：native grouped foreach/list顺序及membership历史、同步JCS
发布到回调执行的时差、完整sender的负ACK/重传/资源失败处理、部分native
checksum来源与timer wheel相位、所有驱动和长期硬件交错。本批没有把
这些问题算作已对齐。
