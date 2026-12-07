# ac100-rev

> V6 调度策略按原固件有效入口核查；模拟/单 AP 结果不证明算法等价。最新逐路径说明与本轮发现的偏差见 [客户端漫游复核](docs/client-roaming-paths.md)，部署时点见 [部署记录](docs/go-live-status.md)。

> 2026-12-07再次核验并修正动态发送应答语义、V4候选准备、实际信道回调、AP本地WLAN槽位及校时队列。后续又修正PMK生命周期、重传超时竞态、RSSI老化及RD/WLAN禁用回调，并继续补齐异常重连快照、间接timer顺序、ent0拆除和DATA_CHECK恢复通知。完整证据和验证边界见[动态路径对齐报告](docs/ac-entry-callback-reaudit-20261207.md)；此前与此冲突的顺序/未知率描述以报告为准。12月7日晚已用最新原厂配置启动实例并接入两台AP，部署与现场观察见[部署记录](docs/go-live-status.md)和[AP执行及多客户端核验](docs/ap-roaming-execution-review-20261207.md)。


Reverse-engineering workspace for the TP-Link TL-AC100 `uac` binary (CAPWAP
AC controller, MIPS32 big-endian, dynamically linked against uClibc/GnuTLS)
and a from-scratch, pure-Go reimplementation of it.

**Status**: the standalone Go daemon manages a real TL-7AP5100HC AP through
a pure-Go DTLS 1.0 compatibility transport. The embedded Web UI covers AP
management, WLAN services, radio controls, clients and wireless history,
AP coordination, Mesh and capability-dependent options. Selective TP-Link AP
DHCP is available separately from the lab's ordinary DHCP/DNS/NAT tools.
Controller logic has UDP simulated-AP and API/UI regression coverage; real
multi-AP roaming and hardware-specific behavior remain compatibility checks.
See [AC acceptance](docs/ac-acceptance.md), [measured progress](docs/go-live-status.md)
and [product scope](docs/implementation-plan.md). QEMU is a reference controller,
not a runtime dependency. Delivery builds use `CGO_ENABLED=0`.

## Layout

| path | contents |
|---|---|
| `uacgo/` | the Go reimplementation (`capwap` wire codecs, `cweng` engine+FSM+DTLS, `jcs` control-socket handlers, `store` SQLite layer, `cmd/acd` daemon) |
| `uacgo/data/` | firmware-derived runtime data the daemon reads from files (AP DB seed and protocol reference data) |
| `notes/` | evidence notes with binary addresses for every implemented conclusion (`00-architecture.md`), element registry (`elements.tsv`), dispatch registry (`registry.tsv`), per-function retrieve sequences (`element_retseq.txt`) |
| `firmware/usr/sbin/` | the `uac` binary and the firmware-shipped symbol tables (`uac_symbol_fun` 5683 functions, `uac_symbol_obj` 1213 objects). The firmware image is publicly downloadable from the vendor site |
| `asm/` | one annotated disassembly file per function (symbol names from the shipped tables) |
| `ghidra-export/` | full Ghidra decompilation (one pseudocode file per function), extracted vendor packet fixtures, element registry dump, string table |
| `tools/` | the extraction/annotation tooling (objdump annotator, Ghidra batch exporter, element-registry extractor, call-site argument extractor) |
| `uacgo/docs/ondevice-verify.md` | the remaining on-device verification checklist (needs a real TL-AC100 / live AP) |

## Environment

Start with `source tools/env.sh` and `python3 tools/check_env.py`. The
QEMU/vendor-Web evidence uses TL-AC100 V6.0 **1.0.3 Build 260817 Rel.68871n**
and a separate complete rootfs; the checked-in legacy binary has a different
address map. See [docs/setup.md](docs/setup.md) for installation, firmware
import, native Linux USB/AP networking, and both extraction workflows.

## Build / test

```
cd uacgo
CGO_ENABLED=0 go build ./...
go test ./...           # packet fixtures in ghidra-export/data are exercised
AC100_REV_ROOT=/path/to/checkout go test ./...   # optional override
```

Needs Go 1.26+ and network access for the first module download — nothing
else. To rebuild the reverse-engineering corpus from the binary (annotated
disassembly, Ghidra pseudocode, registries) or to keep reversing, see
**`docs/setup.md`** (full toolchain walkthrough: objdump/Ghidra versions,
exact commands, env vars, known pitfalls).

The daemon reads its runtime data from a data directory (see
`cmd/acd` flags): `identity.json` / `apdb.json` / `controller.json`.
Standalone WLAN/RF configuration has one authority in `controller.json`;
SQLite retains AP identity IDs. The legacy JCS server and SQLite WLAN/RF
response builders are research adapters and are not registered by `acd`.
`rate-default.bin` and reconstructed `profile.ini` are only needed by
reference adapters. Standalone startup does not read the original hardware
profile. Program capacities have Go defaults and can be edited live on the
**程序配置** page; they are saved in `controller.json` and included in backups.
AP capabilities, wire constraints and firmware roaming/RRM policies remain
separate from these budgets.

The optional AP DHCP service is managed under **AP管理 → AP DHCP服务**:
enable/disable, pool, reservations and leases. Settings are saved separately in
`data/ap-dhcp.json`; an explicit `--ap-dhcp` file is a seed until the first web
save. Fresh installations start disabled. See the [firmware protocol review](docs/ap-dhcp-review.md)
for the AP's option60 acceptance check and option138 controller discovery.


## Field logs and handover

See [the field log and troubleshooting guide](docs/field-observability.md) for
command correlation, V4/V6 roaming decisions, actual dispatch evidence,
known failure patterns, read-only queries and the persistent observer.
Real network logs, captures, identities and backup data remain private;
the guide uses anonymized cases and synthetic addresses.

## Original AC backup migration

`go -C uacgo run ./cmd/acconvert` converts an original encrypted AC export
offline into Go configuration and a review report. It preserves client aliases
from the authentication database while excluding authentication and AC Linux
configuration. See [backup migration](docs/vendor-backup-import.md), especially
the V4/V6 decision families, including candidate/rate/PMK differences.

## Docker / RouterOS Container

Two container profiles are available: non-root without DHCP, or AP-only DHCP
with the required network capabilities. Build Linux arm64 images and RouterOS
Docker-save archives with `./tools/build_docker.sh`; add
`--platform linux/amd64,linux/arm64` for both architectures. Set `AC_HTTP_PORT`
in the Compose environment or RouterOS env list to change the Web port.
See [container deployment](deploy/docker/README.md) for both configurations,
certificate mounts, persistent data and RouterOS veth setup.

## Evidence method

Current V6 strategy and protocol conclusions are traced to the supplied
firmware's active entry points, call sites and compiled data. The version-pinned
[policy audit](docs/mobility-parity-audit.md) and
[bidirectional index](docs/uac-web-parity-map.json) distinguish active code,
excluded features, legacy research adapters and unknown flash-only settings.
Older address notes and fixture tests are references; they do not prove V6
policy equivalence. `tools/audit_mobility_firmware.py` and
`tools/check_parity_map.py` reproduce the static evidence checks.

Implementation and device-validation boundaries are documented in
[uacgo/docs/ondevice-verify.md](uacgo/docs/ondevice-verify.md). Pion DTLS 1.2
component tests and the AP's legacy DTLS compatibility transport are separate;
passing fixture tests alone does not establish device interoperability.

## Notes for contributors

- Keep everything pure Go / zero cgo.
- When a new protocol conclusion is added, cite the binary address in
  `notes/00-architecture.md` and extend `element_retseq.txt` if it
  touches an element codec.
- The vendor certificate files are the ones shipped inside the public
  firmware image; nothing here is device-specific.

V4/V6 roaming policy review: [source mapping](docs/cross-version-mobility-review.md), [firmware quirks and intentional fixes](docs/firmware-mobility-quirks.md).

AP capability and model restrictions: [firmware mapping, native readback, and signal semantics](docs/ap-capability-audit.md).

AP reporting differences: [official firmware comparison for signal and client rates](docs/ap-reporting-review.md).

漫游与射频优化可[按功能选择V4/V6策略](docs/component-strategy-versions.md)，两处选择互相独立。


AP首次接入与型号模板的来源、重连及失败分支见[接入核对](docs/ap-onboarding-review.md)。

客户端厂商显示使用完整IEEE地址分配库，优先显示中文参考名；数据范围、翻译来源与更新方式见[OUI与终端识别](docs/oui-registry.md)。
