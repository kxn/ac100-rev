#!/usr/bin/env python3
"""Execute V4 WLAN ADD worker construction and original element serializers.

The native worker, pending cursor helpers and 8/16/32/raw/IP writers execute.
Synthetic SQL records come from the original row parser. AP/RD/model lookup,
capability/WPA3/MLO lookup, bind-VLAN lookup, allocation, packet/list containers,
OS locks and transport are explicit substitutes. cw_service_msg_add delegates
payload serialization to a separate VM running the original assembler so it
cannot perturb the worker's registers. It does not run an AP, driver, ACK or
full controller. Only selected capabilities/security modes are exercised.
"""
from collections import deque
import hashlib
import itertools
import json
from pathlib import Path

from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, execute, vm
from audit_mesh_paths import arg
from audit_mobility_firmware import ELF32BE
from audit_wlan_packet_worker import Worker
from audit_wserv_projection import base, restore

ROOT = Path(__file__).resolve().parents[1]
ASSEMBLERS = {0x400:'cw_80211_add_wlan_assemble', 0x403:'cw_80211_delete_wlan_assemble',
              9:'cw_priv_wsrv_para_assemble', 0x63:'cw_priv_wsrv_para_new_assemble',
              0x94:'cw_priv_wsrv_enable_para_assemble', 0x45:'cw_priv_bw_ctrl_assemble',
              0xc0:'cw_priv_config_extension_assemble'}
WRITERS = ['cw_protocol_restore8', 'cw_protocol_restore16', 'cw_protocol_restore32',
           'cw_protocol_restore_raw_bytes', 'cw_protocol_restore_ip']


class AddWorker(Worker):
    def __init__(self, elf, columns, caps, wpa3=True, mlo=False, radios=1, slots=1):
        super().__init__(elf)
        self.serial = vm(elf, list(ASSEMBLERS.values()) + WRITERS)
        # Serializers contain PIC jump tables in the original read-only data.
        for kind, _, va, _, size, _, _, _ in elf.segments:
            if kind == 1: self.serial.u.mem_write(va, elf.read(va,size))
        m = self.m
        from unicorn import UC_HOOK_CODE
        self.pcs=deque(maxlen=20)
        m.u.hook_add(UC_HOOK_CODE,lambda u,pc,size,data:self.pcs.append(pc))
        self.record = bytes.fromhex(restore(elf, columns)['records'][0])
        self.built, self.appended, self.parsed, self.allocated = [], [], {}, 0x180000
        self.max_radios, self.max_slots = radios, slots
        m.handlers[SYM['rdmngr_profile_get_max_rd_per_ap'][0]] = lambda:m.ret(self.max_radios)
        m.handlers[SYM['rdmngr_profile_get_max_wlan_per_rd'][0]] = lambda:m.ret(self.max_slots)
        for r in range(radios):
            m.word(self.types+r*4, self.types+0x100+r*0x100)
        m.u.mem_write(self.state, b'\0\0\1\0\0')
        m.u.mem_write(self.types+0x100, b'\1')
        def alloc(size):
            p=self.allocated
            self.allocated += ((max(size, 16)+15)//16)*16+16
            assert self.allocated < 0x1d0000
            m.u.mem_write(p, bytes(max(size,16)))
            return p
        m.handlers[0x408450] = lambda:m.ret(alloc(m.arg(0)))
        m.handlers[0x4082a0] = lambda:m.ret(alloc(m.arg(0)*m.arg(1)))
        m.handlers[0x407b90] = lambda:m.ret(len(bytes(m.u.mem_read(m.arg(0),1024)).split(b'\0',1)[0]))
        def node():
            p=alloc(80); m.word(p+12,alloc(96));m.ret(p)
        def packet():
            p=alloc(80);self.parsed[p]=dict(type=m.arg(0),elements=[]);m.ret(p)
        def lookup():
            m.u.mem_write(m.arg(1),self.record);m.ret(0)
        def bind_vlan():
            m.u.mem_write(m.arg(2),(200).to_bytes(2,'big'));m.ret(0)
        m.handlers[SYM['wserv_db_get_entry_by_id'][0]] = lookup
        m.handlers[SYM['wserv_db_rd_get_wserv_id'][0]] = lambda:m.ret(7)
        m.handlers[SYM['wserv_db_rd_get_bind_vlan_by_wserv_id'][0]] = bind_vlan
        m.handlers[SYM['rdmngr_db_get_rd_freq_band'][0]] = lambda:m.ret(0)
        m.handlers[SYM['apmngr_db_capacity_support'][0]] = lambda:m.ret(int(m.arg(2) in caps))
        m.handlers[SYM['apdb_support_wpa3_by_id'][0]] = lambda:m.ret(int(wpa3))
        m.handlers[SYM['apmngr_db_is_ap_support_ssid_mlo_feature'][0]] = lambda:m.ret(int(mlo))
        m.handlers[SYM['cw_user_send_pkt_node_create'][0]] = node
        m.handlers[SYM['cw_parsed_pkt_create'][0]] = packet
        def message():
            typ=m.arg(1)
            pointer=m.arg(2)
            if typ==0x25:
                typ=arg(m,4);pointer=arg(m,5)
            payload=self.serialize(typ,pointer)
            self.parsed[m.arg(0)]['elements'].append(dict(type=typ,value=payload.hex()))
            m.ret(0)
        m.handlers[SYM['cw_service_msg_add'][0]]=message
        def assemble():
            packet=self.parsed[m.arg(1)]
            self.built.append(packet)
            m.ret(0)
        m.handlers[SYM['capwap_packet_assemble'][0]]=assemble
        m.handlers[0x4086b0]=lambda:(self.appended.append(m.arg(1)),m.ret(0))

    def serialize(self, typ, pointer):
        m=self.serial
        m.u.mem_write(0x100000,bytes(self.m.u.mem_read(0x100000,0x100000)))
        buf,row,out=0x100100,0x100200,0x170000
        m.u.mem_write(buf,bytes(32));m.word(buf,out);m.word(buf+8,8192)
        m.u.mem_write(row,bytes(32));m.word(row+0x10,pointer)
        try: result=execute(m,ASSEMBLERS[typ],buf,row)
        except Exception as err: raise RuntimeError(f'assembler {typ:#x} pointer {pointer:#x}') from err
        n=int.from_bytes(m.u.mem_read(buf+4,2),'big')
        if result==0xffffffff and n:
            # cw_service_msg_add normally supplies this container length.
            m.u.mem_write(row+14,n.to_bytes(2,'big'))
            m.u.mem_write(buf+4,bytes(2))
            result=execute(m,ASSEMBLERS[typ],buf,row)
            assert result==0,(hex(typ),result,n)
        assert result!=0xffffffff,(hex(typ),result)
        n=int.from_bytes(m.u.mem_read(buf+4,2),'big')
        assert n>0,(hex(typ),result)
        return bytes(m.u.mem_read(out,n))

    def run(self):
        try: result=self.drain()
        except Exception as err:
            from unicorn.mips_const import UC_MIPS_REG_PC
            raise RuntimeError(f'worker PC {self.m.u.reg_read(UC_MIPS_REG_PC):#x}, built {self.built}, tail {[hex(p)for p in list(self.pcs)[-14:]]}') from err
        assert result==1 and len(self.built)==len(self.appended),(result,self.built,self.appended)
        return self.built


def cursor_vectors(elf):
    rows=[]
    for edit_earlier in (False,True):
        w=AddWorker(elf,base(),{13,17,32,63},mlo=True,radios=2,slots=3)
        m=w.m
        m.u.mem_write(w.state,b'\xff\xff\0\0\0')
        for r in range(2):m.u.mem_write(w.types+0x100+r*0x100,bytes(3))
        binding,service=0x1b0000,0x1c0000
        m.u.mem_write(service,w.record)
        def add(radio,slot):
            m.word(binding,0x30|radio);m.u.mem_write(binding+4,bytes([slot]))
            assert execute(m,'_uac_wserv_add_cb',binding,service)==0
        queued=[(2,3),(1,2),(2,1)]
        for radio,slot in queued:add(radio,slot)
        sent=[]
        for step in range(7):
            before=len(w.built)
            result=w.drain()
            assert result in (1,2)
            for packet in w.built[before:]:
                for element in packet['elements']:
                    if element['type'] in (0x400,0x403):sent.append([element['type'],element['value'][:4]])
            if step==0 and edit_earlier:add(1,2)
            if w.bytes()[:4]=='ffff':
                assert w.drain()==1
                break
        expected=[[0x400,'0102'],[0x400,'0201'],[0x400,'0203']]
        if edit_earlier:expected[1:1]=[[0x403,'0102'],[0x400,'0102']]
        assert sent==expected,(sent,expected)
        rows.append(dict(queued=queued,edit_earlier=edit_earlier,operations=sent,after=w.bytes()))
    return rows


def nas_vectors(elf):
    rows=[]
    for text in ('','x'*128,'y'*129,'NAS\0ignored'):
        columns=dict(base(),ssid_id=text)
        w=AddWorker(elf,columns,{13,17,32,63},mlo=False)
        rows.append(dict(columns=columns,packets=w.run()))
    return rows


def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    rows=[]
    for cap63,cap32,encryption,enabled,wpa3,mlo in itertools.product((False,True),(False,True),(0,1,4),(False,True),(False,True),(False,True)):
        caps={13,17}|({63}if cap63 else set())|({32}if cap32 else set())
        columns=dict(base(),encryption=str(encryption),enable='on'if enabled else'off',auth='3'if encryption==4 else'2',mlo_switch=str(int(mlo)))
        w=AddWorker(elf,columns,caps,wpa3=wpa3,mlo=True)
        try: packets=w.run()
        except Exception as err: raise RuntimeError((cap63,cap32,encryption,enabled))from err
        rows.append(dict(cap63=cap63,cap32=cap32,encryption=encryption,enabled=enabled,
                         wpa3=wpa3,mlo=mlo,columns=columns,packets=packets,after=w.bytes(),
                         kind=int(w.m.u.mem_read(w.types+0x100,1)[0])))
    names=['_uac_wserv_packet_send_callback','_uac_wserv_packet_next_cur_id_update_by_ap_id']+list(ASSEMBLERS.values())+WRITERS
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest())for n in names]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,rows=rows,cursor_rows=cursor_vectors(elf),nas_rows=nas_vectors(elf),
        gate_scope='ADD worker low1 is injected directly; disabled non-cap63 rows exercise construction only, not producer eligibility.'),indent=2))


if __name__=='__main__':main()
