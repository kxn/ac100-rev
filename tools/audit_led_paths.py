#!/usr/bin/env python3
"""Execute original V4 LED echo/action/timer/lifecycle and event6 paths.

Named original MIPS routines own configured/status/sent writes, first-echo
submission boundaries, delay calculation, timer operation selection, callback
rearming, RUN0 cleanup, standby reset and event6's station release visitor.
AP lookup, decoded element access, master/address selection, clock/localtime,
locks, allocation, packet construction/submission, timer service and SQL enqueue
are substitutes. Callback-list dispatch is replaced by the registered wstation
event6 target (captured by executing its original initializer); its native
free-AP/radio iteration runs, station-row freeing is a stub. The LED SQL
consumer runs separately on captured messages. No sockets, APs, threads or
driver callbacks run. This does not establish complete AP config-editor parity.
"""
import hashlib
import json
from unicorn.mips_const import UC_MIPS_REG_A0, UC_MIPS_REG_A3, UC_MIPS_REG_PC, UC_MIPS_REG_SP
from audit_four_round_paths import IMAGES
from audit_hdap_paths import SYM, vm, execute
from audit_native_config_checksum import OBJECTS
from audit_mobility_firmware import ELF32BE
from audit_rate_projection import ROOT

NAMES = ['_apmngr_pkt_echo_req_listen', 'apmngr_ap_led_update',
         'apmngr_led_timer_start', 'apmngr_led_timer_handler',
         '_apmngr_systime_led_timer_callback', '_apmngr_tmo_caculate',
         'apmngr_db_ap_led_update', 'apmngr_db_ap_ledsent_set',
         'apmngr_db_entry_led_set', 'apmngr_db_ap_run_state_update',
         'apmngr_db_ap_led_timer_start', 'apmngr_db_ap_led_timer_stop',
         'apmngr_multilink_switch_to_standby', 'apmngr_pkt_led_pkt_send',
         '_apmngr_db_sqlite_ap_led_update', 'apmngr_evt_notify',
         'uac_wstation_init', '_uac_wsta_ap_disconnect',
         'uac_wstation_free_all_sta_in_ap', 'wsta_db_free_ap_sta',
         'apmngr_ap_cfg_edit','apmngr_db_is_led_timer_cfg_changed']

class LED:
    def __init__(self, elf, configured=1, status=0, sent=0, master=True,
                 state=2, role=0, sync=False, scheduled=False, fail=False,
                 clock=(0,12,0,0), close=(7,23,0,0), open_=(7,6,0,0), report=1,support_sync=False):
        self.elf=elf; self.m=m=vm(elf,NAMES)
        self.row=0x120000+728
        self.master=master;self.fail=fail;self.clock=clock;self.report=report
        self.trace=[];self.packets=[];self.messages=[];self.sql=[];self.timers={};self.serial=0
        self.next_alloc=0x150000;self.last_value=0;self.registration=None
        row=self.row
        m.word(OBJECTS['apmngr_ap_num_max'],32);m.word(OBJECTS['g_apmngr_entry_array'],0x120000)
        m.word(row+0xc,1);m.word(row+0x1c,1);m.u.mem_write(row+0x10,b'\0\1')
        m.word(row+0x14,role);m.word(row+0x2ac,state)
        m.word(row+0x1b8,configured);m.word(row+0x288,status);m.word(row+0x28c,sent)
        m.u.mem_write(row+0x130,bytes([int(sync)]));m.word(row+0x254,0x400 if sync or support_sync else 0)
        m.u.mem_write(row+0x1bc,bytes([int(scheduled)]));m.u.mem_write(row+0x1bd,bytes(close));m.u.mem_write(row+0x1c1,bytes(open_))
        m.word(row+0x290,0xffffffff)
        m.u.mem_write(0x130000,bytes(64));m.u.mem_write(0x131000,b'\0\1');m.word(0x132000,report or 0)
        def entry(): m.u.mem_write(m.arg(1),bytes(m.u.mem_read(row,728)));m.ret(0)
        def allocate():
            p=self.next_alloc;self.next_alloc+=0x100;m.ret(p)
        def append_address():
            m.word(m.arg(0)+8,m.word(m.arg(0)+8)+1);m.ret(0)
        def addresses():
            sp=m.u.reg_read(UC_MIPS_REG_SP)
            assert m.word(sp+16)==0xffffffff
            m.word(m.arg(1)+8,1);m.ret(0)
        def add():
            sp=m.u.reg_read(UC_MIPS_REG_SP);assert m.word(sp+16)==0x39
            self.last_value=m.word(m.word(sp+20));m.ret(0)
        def submit():
            recipients=m.word(m.arg(0)+8)
            self.trace.append(['submit',self.last_value,recipients,self.fail])
            if recipients:self.packets.append(self.last_value)
            m.ret(-1 if self.fail else 0)
        def notify():
            self.messages.append((m.arg(0),bytes(m.u.mem_read(m.arg(1),m.arg(2)))));m.ret(0)
        def timer():
            self.serial+=1
            argument=m.u.reg_read(UC_MIPS_REG_A3)
            self.timers[self.serial]=dict(seconds=m.arg(0),callback=m.arg(2),argument=argument,operation=m.u.mem_read(row+0x294,1)[0])
            self.trace.append(['timer',self.serial,m.arg(0),self.timers[self.serial]['operation']]);m.ret(self.serial)
        def cancel():
            self.trace.append(['cancel',m.arg(0)]);self.timers.pop(m.arg(0),None);m.ret(0)
        def localtime():
            weekday,hour,minute,second=self.clock
            for off,value in ((0,second),(4,minute),(8,hour),(24,weekday)):m.word(0x140000+off,value)
            m.ret(0x140000)
        def event():
            assert m.arg(0)==6
            self.trace.append(['event6',m.word(m.arg(1)+0x288)])
            # Replace only list dispatch; execute the original registered
            # callback, free-AP shim and radio visitor with the same entry.
            m.u.reg_write(UC_MIPS_REG_A0,m.arg(1))
            m.u.reg_write(UC_MIPS_REG_PC,SYM['_uac_wsta_ap_disconnect'][0])
        def free_radio():
            assert m.arg(2)==0
            self.trace.append(['free_radio',m.arg(0),m.arg(1)]);m.ret(0)
        def registration():
            self.registration=dict(priority=m.word(m.arg(0)+16),event6=hex(m.word(m.arg(0)+0x24)));m.ret(0)
        def read_string(pointer):
            if pointer>=0x400000:return elf.read(pointer,256).split(b'\0',1)[0].decode()
            return bytes(m.u.mem_read(pointer,512)).split(b'\0',1)[0].decode()
        def snprintf():
            sp=m.u.reg_read(UC_MIPS_REG_SP)
            text=read_string(m.arg(2))%(read_string(m.u.reg_read(UC_MIPS_REG_A3)),m.word(sp+16),m.word(sp+20))
            m.u.mem_write(m.arg(0),(text.encode()+b'\0')[:m.arg(1)]);m.ret(len(text))
        def strncpy():
            value=read_string(m.arg(1)).encode()[:m.arg(2)].ljust(m.arg(2),b'\0')
            m.u.mem_write(m.arg(0),value);m.ret(m.arg(0))
        for name in ('apmngr_db_entry_get_by_id','apmngr_db_entry_get_by_mac'):m.handlers[SYM[name][0]]=entry
        m.handlers[SYM['multi_link_status_get'][0]]=lambda:m.ret(int(self.master))
        m.handlers[SYM['cw_msg_ele_priv_val_get_from_pkt'][0]]=lambda:m.ret(0x132000 if self.report is not None else 0)
        m.handlers[SYM['serv_wtp_address_arg_add'][0]]=append_address
        m.handlers[SYM['apmngr_db_get_addr_by_capacity'][0]]=addresses
        for name in ('serv_wtp_address_arg_init','serv_wtp_address_arg_destroy','cw_pkt_buf_destroy','cw_parsed_pkt_destroy','capwap_packet_assemble','capwap_parsed_packet_dump',
                     'wsta_db_init','wsta_db_uninit','uac_wstation_pkt_init','uac_wstation_pkt_uninit','rdmngr_callback_register','wsta_db_event_register','wserv_db_event_register','multi_link_reg','apmngr_support_capacity_register','uac_wstation_help_reg'):
            m.handlers[SYM[name][0]]=lambda:m.ret(0)
        m.handlers[SYM['cw_pkt_buf_create'][0]]=lambda:m.ret(0x110000)
        m.handlers[SYM['cw_parsed_pkt_create'][0]]=lambda:m.ret(0x111000)
        m.handlers[SYM['cw_service_msg_add'][0]]=add
        m.handlers[SYM['serv_packet_send'][0]]=submit
        m.handlers[SYM['apmngr_db_sqlite_notify_msg'][0]]=notify
        m.handlers[SYM['apmngr_callback_proc'][0]]=event
        m.handlers[SYM['wsta_db_free_rd_sta'][0]]=free_radio
        m.handlers[SYM['rdmngr_profile_get_max_rd_per_ap'][0]]=lambda:m.ret(2)
        m.handlers[SYM['apmngr_db_get_ap_max'][0]]=lambda:m.ret(32)
        m.handlers[SYM['apmngr_callback_register'][0]]=registration
        m.handlers[0x408450]=allocate;m.handlers[0x407df0]=lambda:m.ret(0)
        m.handlers[0x408340]=timer;m.handlers[0x408060]=cancel
        m.handlers[0x407e70]=lambda:m.ret(1000000)
        # localtime's ELF symbol is a PLT wrapper; use the actual JAL target.
        m.handlers[0x4078e0]=lambda:m.ret(1000000)
        m.handlers[0x407310]=localtime
        m.handlers[0x4077b0]=snprintf;m.handlers[0x407920]=strncpy
        m.handlers[0x407d60]=lambda:(self.sql.append(read_string(m.arg(1))),m.ret(0))
        m.handlers[0x4084d0]=lambda:m.ret(0)
        m.handlers[0x51ad88]=lambda:m.ret(0)
        m.handlers[SYM['apmngr_db_is_cfg_changed'][0]]=lambda:m.ret(1)
        m.handlers[SYM['apmngr_db_is_pack_cfg_changed'][0]]=lambda:m.ret(0)
        m.handlers[SYM['apmngr_ap_cloud_config_id_re_update'][0]]=lambda:m.ret(0)
        m.handlers[SYM['apmngr_pkt_config_update_request_pkt_send'][0]]=lambda:m.ret(0)
        def set_config():
            self.trace.append(['config_set'])
            m.u.mem_write(row+0x40,bytes(m.u.mem_read(m.arg(1),0x1c8)));m.ret(0)
        m.handlers[SYM['apmngr_db_entry_cfg_set'][0]]=set_config
        m.handlers[0x407d10]=lambda:m.ret((read_string(m.arg(0))>read_string(m.arg(1)))-(read_string(m.arg(0))<read_string(m.arg(1))))
    def call(self,name,*args):return execute(self.m,name,*args)
    def snapshot(self):
        m,row=self.m,self.row
        for typ,message in self.messages:
            if typ==0xb:
                m.u.mem_write(0x133000,message)
                assert self.call('_apmngr_db_sqlite_ap_led_update',0x133000)==0
        self.messages.clear()
        return dict(configured=m.word(row+0x1b8),status=m.word(row+0x288),sent=m.word(row+0x28c),sync=bool(m.u.mem_read(row+0x130,1)[0]),scheduled=bool(m.u.mem_read(row+0x1bc,1)[0]),
                    packets=self.packets,timers=[dict(seconds=t['seconds'],operation=t['operation']) for t in self.timers.values()],trace=self.trace,sql=self.sql)

def main():
    path,digest=IMAGES['v4'];elf=ELF32BE(ROOT/path,digest)
    rows=[]
    inputs=[{},dict(configured=0),dict(configured=0,report=1,fail=True),dict(configured=0xffffffff),dict(report=None),dict(sent=1,status=1,report=0),dict(sent=1,status=2,report=1),dict(sent=1,status=1,report=0,sync=True),dict(configured=0,sync=True),dict(sent=1,status=1,report=0,role=7),dict(role=7),dict(master=False,sent=0,status=1,report=0,sync=True),dict(scheduled=True),dict(scheduled=True,clock=(0,23,0,0)),dict(scheduled=True,close=(7,6,0,0),open_=(7,6,0,0))]
    for args in inputs:
        vm_=LED(elf,**args);assert vm_.call('_apmngr_pkt_echo_req_listen',1,0x130000)==0
        rows.append(dict(kind='echo',input=args,output=vm_.snapshot()))
    for args,op in [({},2),(dict(status=1),2),(dict(status=1,fail=True),2),(dict(status=2),2),(dict(status=1,master=False),2),(dict(status=1,state=0),2),(dict(status=1,state=3,sync=True),2),(dict(status=1,scheduled=True),2),(dict(status=2,sync=True),1),(dict(status=1,sync=True),2),(dict(status=1,role=7),2),(dict(status=1,role=5),2)]:
        vm_=LED(elf,**args);result=vm_.call('apmngr_ap_led_update',0x131000,1,op)
        rows.append(dict(kind='action',input=args,operation=op,result=result,output=vm_.snapshot()))
    for clock,close,open_ in [((0,12,0,0),(7,23,0,0),(7,6,0,0)),((0,6,0,0),(7,23,0,0),(7,6,0,0)),((0,23,0,0),(7,23,0,0),(7,6,0,0)),((1,12,34,56),(2,8,1,2),(5,17,4,3)),((6,23,59,59),(0,0,0,1),(4,2,3,4)),((0,6,0,0),(7,6,0,0),(7,6,0,0))]:
        vm_=LED(elf,scheduled=True,clock=clock,close=close,open_=open_)
        assert vm_.call('apmngr_led_timer_start',1,0x134000)==0
        rows.append(dict(kind='plan',clock=clock,close=close,open=open_,current=vm_.m.word(0x134000),output=vm_.snapshot()))
    for args in [dict(status=1,sent=1),dict(status=1,sent=1,fail=True),dict(status=1,sent=1,master=False)]:
        vm_=LED(elf,scheduled=True,**args);assert vm_.call('apmngr_led_timer_start',1,0x134000)==0
        old=next(iter(vm_.timers.values()));vm_.clock=(0,23,0,0)
        vm_.call('apmngr_led_timer_handler',old['argument'])
        rows.append(dict(kind='expiry',input=args,output=vm_.snapshot()))
    for args in [dict(status=2,sent=1),dict(status=2,sent=1,master=False),dict(status=2,sent=1,state=0)]:
        vm_=LED(elf,scheduled=True,**args);vm_.call('apmngr_led_timer_start',1,0x134000)
        vm_.clock=(0,6,0,0)
        vm_.call('_apmngr_systime_led_timer_callback',vm_.row)
        rows.append(dict(kind='clock_change',input=args,output=vm_.snapshot()))
    for kind in ('standby','offline'):
        vm_=LED(elf,scheduled=True,status=2,sent=1);vm_.call('apmngr_led_timer_start',1,0x134000)
        vm_.call('apmngr_multilink_switch_to_standby',1) if kind=='standby' else vm_.call('apmngr_db_ap_run_state_update',1,0)
        rows.append(dict(kind=kind,output=vm_.snapshot()))
    assert rows[-2]['output']['sent']==0 and rows[-2]['output']['status']==2 and len(rows[-2]['output']['timers'])==1
    assert rows[-1]['output']['sent']==0 and rows[-1]['output']['status']==0 and not rows[-1]['output']['timers']
    edits=[({},dict(configured=0),False,False),(dict(status=1,sent=1),dict(scheduled=True),False,False),(dict(status=2,sent=1,support_sync=True),dict(sync=True),True,False),(dict(status=2,sent=1,support_sync=True),dict(sync=True,scheduled=True),True,False),(dict(status=2,sent=1,support_sync=True),dict(sync=True,scheduled=True),True,True),(dict(status=2,sent=1,scheduled=True),dict(scheduled=False),False,False)]
    for args,changes,packed,failure in edits:
        vm_=LED(elf,**args);m=vm_.m
        if args.get('scheduled'):vm_.call('apmngr_led_timer_start',1,0x134000)
        m.u.mem_write(0x160000,bytes(m.u.mem_read(vm_.row+0x40,0x1c8)))
        if 'configured' in changes:m.word(0x160000+0x178,changes['configured'])
        if 'sync' in changes:m.u.mem_write(0x160000+0xf0,bytes([int(changes['sync'])]))
        if 'scheduled' in changes:m.u.mem_write(0x160000+0x17c,bytes([int(changes['scheduled'])]))
        m.handlers[SYM['apmngr_db_is_pack_cfg_changed'][0]]=lambda:m.ret(int(packed))
        m.handlers[SYM['apmngr_pkt_config_update_request_pkt_send'][0]]=lambda:(vm_.trace.append(['base',failure]),m.ret(-1 if failure else 0))
        result=vm_.call('apmngr_ap_cfg_edit',1,0x160000)
        rows.append(dict(kind='edit',input=args,changes=changes,base_changed=packed,base_failed=failure,result=result,output=vm_.snapshot()))
    vm_=LED(elf);assert vm_.call('uac_wstation_init')==0
    assert vm_.registration==dict(priority=110,event6=hex(SYM['_uac_wsta_ap_disconnect'][0])),vm_.registration
    # Assertions that distinguish the protocol's three different DB values.
    assert rows[0]['output']['packets']==[1] and rows[0]['output']['sent']==1
    assert rows[2]['output']['status']==2 and rows[2]['output']['sent']==1
    assert rows[3]['output']['packets']==[0xffffffff]
    anchors=[dict(name=n,address=hex(SYM[n][0]),size=SYM[n][1],sha256=hashlib.sha256(elf.read(*SYM[n])).hexdigest()) for n in NAMES]
    print(json.dumps(dict(scope=__doc__,binary_sha256=digest,anchors=anchors,event6_registration=vm_.registration,rows=rows),indent=2))

if __name__=='__main__':main()
