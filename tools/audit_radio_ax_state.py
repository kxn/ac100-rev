#!/usr/bin/env python3
"""Run V4 AX state, Join/master coordinators and SQL write/restore in isolation.

Original MIPS owns sentinel checks, feature selection, writes, update2 requests
and coordinator ordering. The original SQL writer selects text and signedGI;
its output then enters the original SQLite row restore callback. AP/model
lookup, radio indexing, locks, libc formatting, SQLite query/execute, final DB
notifications and network sends are explicit substitutes. No service, driver,
physical AP or native DB worker is run.
"""
import hashlib
import json
import re
from pathlib import Path

from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mesh_paths import arg
from audit_mobility_firmware import ELF32BE
from audit_radio_projection import restore

ROOT = Path(__file__).resolve().parents[1]
INIT = 'rdmngr_db_init_11ax_feature'
CHECK = 'rdmngr_db_check_11ax_feature'
JOIN = 'rdmngr_capwap_callback_join_req_listen'
MASTER = 'rdmngr_multilink_callback_rdmngr_add'
STORE = 'rdmngr_db_sqlite_rd_cfg_update'


def fixture(elf, names, initial, mask, report):
    m = vm(elf, names)
    table, record, features, values = 0x100000, 0x101000, 0x102000, 0x103000
    m.word(0x7cc650, table)
    m.word(0x7cc65c, 8)
    m.word(table, 1)
    m.word(table + 4, record)
    m.word(record, 17)
    m.u.mem_write(record + 50, bytes(initial))
    m.u.mem_write(features + 14, bytes([mask]))
    m.u.mem_write(values, bytes([0] + report))
    trace = []
    for name, value in [('rdmngr_db_generate_rd_idx_by_rd_id', 0),
                        ('apmngr_db_get_ap_max', 16),
                        ('apmngr_db_get_template_max', 4),
                        ('apmngr_db_get_sensor_max', 2)]:
        m.handlers[SYM[name][0]] = lambda value=value: m.ret(value)
    m.handlers[SYM['rdmngr_db_rd_update'][0]] = lambda: (trace.append(['update', m.arg(0), m.arg(1)]), m.ret(0))
    return m, record, features, values, trace


def transition_cases(elf):
    rows = []
    for mask in range(64):
        for initial in ([255]*8, [0]*8, [1]*8, [2]*8,
                        [255, 0, 255, 1, 255, 255, 0, 255],
                        [1, 255, 0, 255, 2, 2, 255, 1]):
            for report in ([0, 1, 1, 0, 1, 2, 1, 0], [255]*8,
                           [2, 2, 2, 2, 2, 255, 2, 2]):
                m, record, features, values, trace = fixture(elf, [INIT, CHECK], initial, mask, report)
                steps = []
                for phase in ('join', 'master', 'join', 'master'):
                    trace.clear()
                    result = execute(m, INIT, 17, features, values) if phase == 'join' else execute(m, CHECK, 17, features)
                    assert result == 0
                    steps.append(dict(phase=phase, raw=list(m.u.mem_read(record+50, 8)), notify=bool(trace)))
                    assert trace in ([], [['update', 17, 2]])
                rows.append(dict(mask=mask, initial=initial, report=report, steps=steps))
    return rows


def coordinator_cases(elf):
    rows = []
    for cap70 in (False, True):
        for report_present in (False, True):
            for result_code in (None, 0, 1):
                for checksum_changed in (False, True):
                    initial, report = [255]*8, [0, 1, 1, 0, 1, 2, 1, 0]
                    m, record, features, values, trace = fixture(elf, [INIT, CHECK, JOIN, MASTER], initial, 63, report)
                    second = record + 0x100
                    m.word(0x10000c, second)
                    m.word(second, 18)
                    m.u.mem_write(second+50, bytes(initial))
                    def lookup():
                        m.u.mem_write(m.arg(1)+16, bytes.fromhex('0001'))
                        m.word(m.arg(1)+64, 99)
                        m.ret(0)
                    def model():
                        assert m.arg(2) == 1  # Always the model's first radio bitmap.
                        m.u.mem_write(arg(m, 4), bytes(m.u.mem_read(features, 16)))
                        m.ret(0)
                    m.word(0x104000, result_code or 0)
                    handlers = {
                        'apmngr_db_entry_get_by_mac': lookup,
                        'apmngr_db_entry_get_by_id': lookup,
                        'apdb_get_radio_extend_capability': model,
                        'cw_msg_ele_val_get': lambda: m.ret(0 if result_code is None else 0x104000),
                        'cw_msg_ele_priv_val_get_from_pkt': lambda: m.ret(values if report_present else 0),
                        'apmngr_db_capacity_support': lambda: (trace.append(['cap', m.arg(2)]), m.ret(int(cap70))),
                        'rdmngr_db_get_ap_radio_cnt': lambda: m.ret(2),
                        'rdmngr_db_generate_rd_idx_by_rd_id': lambda: m.ret(m.arg(0)-17),
                        'rdmngr_db_generate_rd_id': lambda: m.ret(16 + m.arg(1)),
                        'rdmngr_db_rd_entry_get': lambda: (trace.append(['get', m.arg(0)]), m.u.mem_write(m.arg(1), bytes(m.u.mem_read(record+(m.arg(0)-17)*0x100, 84))), m.ret(0)),
                        'rdmngr_db_rd_entry_set': lambda: (trace.append(['set']), m.ret(0)),
                        'rdmngr_wtp_pkt_send': lambda: (trace.append(['send', m.arg(0)]), m.ret(0)),
                    }
                    for name, handler in handlers.items():
                        m.handlers[SYM[name][0]] = handler
                    join_result = execute(m, JOIN, 0x105000, 0x106000)
                    joined, join_trace = list(m.u.mem_read(record+50, 8)), list(trace)
                    assert join_result == (0xffffffff if result_code == 1 else 0)
                    expected_join = report if result_code != 1 and report_present and cap70 else initial
                    assert joined == expected_join
                    assert list(m.u.mem_read(second+50, 8)) == joined
                    trace.clear()
                    assert execute(m, MASTER, 1, int(checksum_changed)) == 0
                    mastered = list(m.u.mem_read(record+50, 8))
                    assert mastered == (report if joined == report else [1, 1, 0, 0, 0, 255, 255, 255])
                    assert list(m.u.mem_read(second+50, 8)) == mastered
                    expected = []
                    for radio in (17, 18):
                        expected += [] if joined == report else [['update', radio, 2]]
                        expected += [['get', radio], ['send', 1] if checksum_changed else ['set']]
                    assert trace == expected, trace
                    rows.append(dict(cap70=cap70, report_present=report_present,
                                     result_code=result_code, checksum_changed=checksum_changed,
                                     join_raw=joined, master_raw=mastered,
                                     join_trace=join_trace, master_trace=list(trace)))
    return rows


def persistence_cases(elf):
    rows = []
    keys = ['downlink_mumimo', 'uplink_mumimo', 'downlink_ofdma',
            'uplink_ofdma', 'twt', 'gi_mode', 'enable_6g', 'enable_6g_psc']
    for value in range(256):
        initial = [(value+i*37) % 256 for i in range(8)]
        m, record, _, _, _ = fixture(elf, [STORE], initial, 63, [0]*8)
        for kind, _, va, _, size, _, _, _ in elf.segments:
            if kind == 1: m.u.mem_write(va, elf.read(va, size))
        m.word(0x7cc66c, 1)  # g_rdmngr_db_ptr
        sql = []
        def text(at):
            return bytes(m.u.mem_read(at, 4096)).split(b'\0', 1)[0].decode()
        def snprintf():
            fmt = text(m.arg(2))
            args = iter(range(3, 200))
            def field(match):
                raw = arg(m, next(args))
                if match[0] == '%s': return text(raw)
                return str(raw-(1<<32) if match[0] == '%d' and raw >= 1<<31 else raw)
            value = re.sub(r'%[sdu]', field, fmt)
            m.u.mem_write(m.arg(0), value.encode()[:m.arg(1)-1]+b'\0')
            m.ret(len(value))
        m.handlers[0x4077b0] = snprintf
        m.handlers[0x407fb0] = lambda: (m.word(arg(m, 3), 1), m.ret(0))
        m.handlers[0x407d60] = lambda: (sql.append(text(m.arg(1))), m.ret(0))
        m.handlers[0x407df0] = lambda: m.ret(0)
        m.handlers[0x408410] = lambda: m.ret(0)
        assert execute(m, STORE, record) == 0
        assert len(sql) == 1
        columns = dict(re.findall(r"(\w+) = '([^']*)'", sql[0]))
        restored = restore(elf, dict(rf_id='17', **{key: columns[key] for key in keys}))
        raw = list(bytes.fromhex(restored['record'])[50:58])
        assert restored['result'] == 0
        rows.append(dict(initial=initial, stored={key: columns[key] for key in keys}, restored=raw))
    return rows


def main():
    path, digest = IMAGES['v4']
    elf = ELF32BE(ROOT/path, digest)
    rows = transition_cases(elf)
    coordinators = coordinator_cases(elf)
    persistence = persistence_cases(elf)
    anchors = [dict(name=n, address=hex(SYM[n][0]), size=SYM[n][1],
                    sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest())
               for n in (INIT, CHECK, JOIN, MASTER, STORE)]
    print(json.dumps(dict(scope=__doc__, binary_sha256=digest, anchors=anchors,
                         rows=rows, coordinators=coordinators, persistence=persistence), indent=2))


if __name__ == '__main__':
    main()
