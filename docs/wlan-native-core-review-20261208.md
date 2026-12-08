# WLAN 原生 core、编辑栈字节与恢复回调复查（2026-12-08）

后续[运行接入复查](native-checksum-runtime-review-20261208.md)已补完整来源的总摘要发送、AP地区/MLO来源和空名单门禁；未知来源与timer调度仍未完成。下文保留本批当时的状态。

本批继续补原生摘要的数据来源，新增 Go 服务配置到原厂217字节 WLAN core 的投影，并修复控制器启动/配置恢复时的 WLAN 重建差异。**运行时总提交仍是 JSON marker，尚未切换到原生摘要。** 未部署、重启或修改现网。

## 已接入的数据与修正

[NativeWLANState](../uacgo/admin/native_wlan_record.go)保存 `WServConfig[300:517]` 及逐字节 Known bitmap，MLO控制字另外保留；enable直接来自当前服务开关。投影按cap43取206或217字节，绑定 VLAN 的504..505由既有摘要 serializer逐槽替换。它使用未按 AP wire 能力过滤的配置，不能用实际发出的 WLAN/IGMP element代替原记录。

SQL恢复的记录先清零，再解析可见字段；现在可从 Go 导入值构建整个217字节。SSID按数据库中的原始文本进入摘要，编码标志不意味着先将字符串转成 GBK。两个 char 字段 `bw_ctrl_enable`、`igmp_drop_unknown` 的整数低8位也按原callback处理，257恢复为1。

元数据不保存第二份 PSK：存储前清除64字节key范围并撤销其Known标志，投影使用当前 `Service.Passphrase` 重建。公开 API 隐藏来源元数据；HTTP编辑忽略传入的来源证明，不能用伪造metadata绕过参数校验。

来源记录和Known变化不属于无线策略。全量回归发现初稿把新metadata算进了服务变化，可能无端重放Mesh绑定、使无线任务身份改变；现已从wire policy、RRM guard、批次身份、serviceVersion和绑定sync判断中排除。原生摘要适配器将来应读取尚未裁剪的原配置。

## 原厂 PSK 有三个栈来源字节

[隔离脚本](../tools/audit_wlan_record_lifecycle.py)执行原厂 `_uac_wserv_jcs_add@5e410c` 和 `_uac_wserv_jcs_modify@5e13b8`，使用非零旧记录，并分别将调用前栈区填为0、0x5a、0xa5。原函数会清SSID尾字节353、清128字节安全union，再向PSK union复制80字节。

PSK输入结构的最后三个字节没有被初始化，却被复制到完整记录的 **443..445**，并参与MD5。相同配置在三种栈初值下，这三字节分别为 `000000`、`5a5a5a`、`a5a5a5`；open模式不受它们影响。这里证明的是栈前置状态会影响结果，**不表示真实原厂进程每次调用都会随机变化**。

Go创建/完整编辑PSK服务时，将这三字节标为未知，不把旧记录或零当作新调用的已知结果。普通投影因此拒绝生成未经证明的完整原生摘要。若获得了实际native记录，则可以保留其来源并完整比较。这个差异影响摘要字节，并非漫游算法本身；本批没有证明它是现网漫游问题的原因。

## SQL重载与长时间运行后的重启

原厂写入SQL的业务字段不包含这三个栈字节；重新加载时，callback清零记录并重建安全union。因此不能让Go一直保存在线阶段的未知padding，或在重启后原样重放整个内存快照。

同一重载callback会把 `igmp_2g_rate`、`igmp_5g_rate`、`igmp_query_interval` 保留为低8位，即使在线JCS存的是完整ushort。Go之前只对原厂备份转换做了此处理，直接加载自身JSON时仍保留在线值。本批把相同重建接到 `New` 和管理恢复路径：重建padding、使用当前key、恢复MLO来源、按原规则处理组播数值，并原子保存规范化后的状态。

例如在线周期257、最大响应10在原厂SQL重载后成为周期1、响应10。原厂callback接受这个组合，Go如果继续用界面约束拒绝它，就会启动失败。现在只有参数与留存原生记录相符时，才允许这些恢复边界；新的HTTP完整编辑仍按界面约束验证，继承未改选项的部分编辑可保留原偏好。没有主动降低响应时间或“修合理”原厂的恢复结果。

## 执行证据与比较范围

[证据](native-wlan-record-lifecycle-evidence.json)包含：

| 输入路径 | 记录场景 | 比较范围 |
|---|---:|---|
| SQL callback | 71 | 完整217字节及enable/MLO控制字；含GBK/UTF8中文SSID、byte257/-1 |
| JCS创建/修改 | 144 | open/PSK/WPA2-WPA3 × 栈初值 × 启停/MLO × 周期125/257；比较全部已知字节，PSK三个栈字节明确未知 |
| 对上述JCS输入再执行SQL恢复 | 144 | Go恢复后的完整217字节、padding清零和ushort低8位 |

每个记录继续进入原始注册分发、RF/WLAN贡献callback和原MD5，在cap43/cap63/SSIDMLO八种组合下比较，共 **2872个唯一摘要组合**。其中PSK编辑的完整摘要比较使用了观察到的原记录，不能据此声称Go推导出了未知的栈前置状态。RF/rate为固定合成原生输入、单radio-slot绑定VLAN200、IP表为空；这不是完整 `admin.Config` 聚合适配或真实AP运行。

JCS执行中的JSON对象、libc、分配、DB写入、绑定、Mesh同步和MD5通知服务均是明确替身；实际记录构造、条件分支及callback调用顺序由原指令决定。浮点输入分支遇到即失败，未默认当作成功。没有运行SQL writer线程、实际packet sender、完整控制器或驱动。

[Go回归](../uacgo/admin/native_wlan_record_test.go)还走HTTP配置恢复、真正的 `New` 重启、重复启动幂等、公开API脱敏、当前口令重建、伪造metadata拒绝和部分编辑保留。原有WLAN复制/创建回归现在比较独立的绑定/策略内容，来源重建另由原始记录回归验证。

## 尚未完成

实时PSK创建/编辑的三个栈来源字节尚不能从可见配置恢复；未配置的部分native字段也仍标未知。总摘要的聚合、所有模块注册穷尽、绑定生命周期/异常callback、空名单发送门禁及真实重连/主备/驱动交错仍待继续核对，不能由本批局部MD5对照推导完全对齐。

最终原指令重跑与保存证据完全一致。全量普通/race各885个顶层用例通过，含子用例1333项、2跳过、16包；152个合同的608个具名测试逐项匹配两份最终通过日志。固件指纹、272个生产Go文件索引、`go vet`和纯Go构建通过。
