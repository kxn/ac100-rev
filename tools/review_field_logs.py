#!/usr/bin/env python3
"""Read controller JSONL and optional GET-only API snapshots; write private observations.

No AP/controller writes, scans, restarts or traffic generation are performed.
One-way `sent` is an accepted submission, not an error or a client roam ACK.
A target transition near a suggestion is temporal evidence, not causation.
"""
import argparse
import collections
import datetime as dt
import json
import os
from pathlib import Path
import shutil
import subprocess
from urllib.request import urlopen


def stamp(value):
    return dt.datetime.fromisoformat(value.replace('Z', '+00:00')).timestamp()


def mac(value):
    return ':'.join(f'{part:02x}' for part in value) if isinstance(value, list) else value


def analyze(directory):
    paths = sorted(directory.glob('controller.jsonl.*'),
                   key=lambda p: int(p.suffix[1:]) if p.suffix[1:].isdigit() else -1,
                   reverse=True) + [directory/'controller.jsonl']
    counts, outcomes, hourly = collections.Counter(), collections.Counter(), {}
    clients, per_ap, gaps, previous = {}, {}, {}, {}
    failures, snapshot_errors, selections, transitions = [], [], [], []
    jobs, queued, roam_sends = {}, {}, []
    denied = collections.Counter()
    first = last = None
    invalid, partial = 0, 0
    for path in paths:
        if not path.is_file():
            continue
        with path.open() as handle:
            for line in handle:
                if not line.endswith('\n'):
                    partial += 1
                    continue
                try:
                    row = json.loads(line)
                    when = stamp(row['time'])
                except (ValueError, KeyError, TypeError):
                    invalid += 1
                    continue
                event = row.get('event', 'unknown')
                counts[event] += 1
                first = when if first is None else min(first, when)
                last = when if last is None else max(last, when)
                hour = dt.datetime.fromtimestamp(when, dt.timezone.utc).strftime('%Y-%m-%dT%H:00Z')
                hourly.setdefault(hour, collections.Counter())[event] += 1
                ap, client = row.get('ap_id', ''), row.get('client', '')
                if event == 'client.transition':
                    clients.setdefault(client, collections.Counter())[row.get('transition')] += 1
                    if row.get('transition') == 'roamed':
                        transitions.append(dict(time=when, ap=ap, client=client))
                if event == 'client.admission' and row.get('result_code', 0) != 0:
                    denied[client] += 1
                if event in ('client.native_snapshot', 'ap.radio_statistics', 'roaming.station_report', 'client.statistics'):
                    per_ap.setdefault(ap, collections.Counter())[event] += 1
                    key = ap+'/'+event
                    if key in previous:
                        gaps[key] = max(gaps.get(key, 0), when-previous[key])
                    previous[key] = when
                    if row.get('error'):
                        snapshot_errors.append({key: row.get(key) for key in ('time', 'ap_id', 'event', 'error')})
                command = row.get('run_id'), row.get('command_id')
                if event == 'command.queued':
                    queued[command] = {key: row.get(key) for key in ('expect_reply', 'operation', 'item')}
                elif event == 'command.completed':
                    request = queued.pop(command, {})
                    outcomes[row.get('outcome')] += 1
                    if row.get('outcome') in ('failed', 'rejected') or row.get('error'):
                        failures.append(dict(time=row['time'], ap=ap, error=row.get('error'), outcome=row.get('outcome'), request=request))
                    if row.get('operation') == 'roaming_result':
                        roam_sends.append(dict(time=row['time'], ap=ap, outcome=row.get('outcome'), error=row.get('error')))
                elif event == 'roaming.selection_result' and row.get('selected_count', 0) > 0:
                    selections.append(dict(time=row['time'], ap=ap, client=client))
                elif event == 'roaming.result_created':
                    result = row['result']
                    stations = []
                    for station in result.get('Stations', []):
                        targets = sorted({mac(result['APs'][c['APIndex']]) for c in station.get('Candidates', [])})
                        stations.append(dict(client=mac(station['MAC']), targets=targets))
                    jobs[(row.get('run_id'), row['job_id'])] = dict(time=when, source=row.get('source_ap'), stations=stations)
    matched = censored = 0
    rapid, last_position = collections.Counter(), {}
    for transition in transitions:
        client = transition['client']
        old = last_position.get(client)
        if old and transition['ap'] != old['ap'] and 0 <= transition['time']-old['time'] < 10:
            rapid[client] += 1
        last_position[client] = transition
    for job in jobs.values():
        complete_window = last is not None and last-job['time'] >= 120
        censored += int(not complete_window)
        found = False
        for station in job['stations']:
            near = [t['time']-job['time'] for t in transitions
                    if t['client'] == station['client'] and t['ap'] in station['targets']
                    and 0 <= t['time']-job['time'] <= 120]
            station['observed_target_transition_seconds'] = round(min(near), 3) if near else None
            found = found or bool(near)
        matched += int(found)
    return dict(first=first, last=last, duration_hours=(last-first)/3600 if first is not None else 0,
                events=counts, command_outcomes=outcomes, command_failures=failures,
                roaming_submissions=roam_sends, selected_decisions=len(selections),
                roaming_jobs=list(jobs.values()), jobs_with_near_target_transition=matched,
                incomplete_outcome_windows=censored, per_ap_reports=per_ap, max_report_gaps_seconds=gaps,
                native_snapshot_errors=snapshot_errors, hourly=hourly, admission_denials=denied,
                clients=[dict(mac=client, **counter) for client, counter in
                         sorted(clients.items(), key=lambda pair:sum(pair[1].values()), reverse=True)],
                rapid_cross_ap_changes_under_10s=rapid,
                invalid_records=invalid, partial_tail_records=partial,
                boundaries=['sent is not an ACK', 'roamed includes same-AP radio changes',
                            'near target transition is not proof of causation',
                            'absence of transition is not proof of failure',
                            'station-report gaps alone do not imply an AP fault'])


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--logs', type=Path, required=True)
    p.add_argument('--output', type=Path, required=True)
    p.add_argument('--url')
    p.add_argument('--archive', action='store_true')
    p.add_argument('--service', help='Read-only systemd process/restart/memory status')
    args = p.parse_args()
    os.umask(0o077)
    args.output.mkdir(parents=True, exist_ok=True)
    directory = args.logs
    if args.archive:
        directory = args.output/'logs'
        shutil.copytree(args.logs, directory, dirs_exist_ok=True)
    report = analyze(directory)
    if args.service:
        try:
            state = subprocess.check_output(['systemctl', 'show', args.service, '-p', 'ActiveState',
                                             '-p', 'MainPID', '-p', 'NRestarts', '-p', 'MemoryCurrent',
                                             '-p', 'MemoryPeak', '-p', 'ExecMainStartTimestamp'], text=True, timeout=5)
            report['service'] = dict(line.split('=', 1) for line in state.splitlines() if '=' in line)
        except (OSError, subprocess.SubprocessError) as e:
            report['service_error'] = str(e)
    if args.url:
        api = {}
        for name, endpoint in [('aps', '/api/aps'), ('clients', '/api/clients'), ('config', '/api/config'),
                               ('mobility', '/api/mobility/status'), ('observability', '/api/observability')]:
            try:
                with urlopen(args.url.rstrip('/')+endpoint, timeout=5) as response:
                    value = json.load(response)
                (args.output/('api-'+name+'.json')).write_text(json.dumps(value, ensure_ascii=False, indent=2)+'\n')
                api[name] = value
            except (OSError, ValueError) as e:
                api[name+'_error'] = str(e)
        report['live'] = dict(aps=[{k:a.get(k) for k in ('id','name','online','state','connected_at','last_seen')} for a in api.get('aps', [])],
                              apply_problems=[v for v in api.get('config', {}).get('apply', []) if v.get('state') in ('failed','blocked','rejected')],
                              observability=api.get('observability'), errors={k:v for k,v in api.items() if k.endswith('_error')})
    report['generated_at'] = dt.datetime.now(dt.timezone.utc).isoformat()
    (args.output/'review.json').write_text(json.dumps(report, ensure_ascii=False, indent=2)+'\n')
    lines = [f"日志覆盖 {report['duration_hours']:.2f} 小时；生成时间 {report['generated_at']}",
             f"命令结果：{dict(report['command_outcomes'])}；失败/拒绝 {len(report['command_failures'])} 条。",
             f"漫游选中 {report['selected_decisions']} 次；结果 {len(report['roaming_jobs'])} 组；单向结果提交 {len(report['roaming_submissions'])} 份。",
             f"其中 {report['jobs_with_near_target_transition']} 组后120秒内有目标位置变化事件；未记录变化不能直接认定失败。",
             f"AP 原生快照错误 {len(report['native_snapshot_errors'])} 条。"]
    for client in report['clients'][:5]:
        lines.append(f"客户端 {client['mac']}：连接 {client.get('connected',0)}，断开 {client.get('disconnected',0)}，位置变化 {client.get('roamed',0)}。")
    for client, number in report['rapid_cross_ap_changes_under_10s'].most_common(5):
        lines.append(f"快速跨AP位置变化样本 {client}：{number} 次间隔不足10秒，需结合关联报文核对；10秒仅为复查筛选条件。")
    if 'live' in report:
        for ap in report['live']['aps']:
            lines.append(f"AP {ap['name'] or ap['id']}：{ap['state']}，最近连接 {ap['connected_at']}。")
        lines.append(f"当前配置异常 {len(report['live']['apply_problems'])} 项；日志状态 {report['live']['observability']}。")
    lines.append('此报告只记录观察，不修改配置；sent不代表终端切换，roamed也包含同AP跨射频变化。')
    (args.output/'review.txt').write_text('\n'.join(lines)+'\n')
    print('\n'.join(lines[:6]))


if __name__ == '__main__':
    main()
