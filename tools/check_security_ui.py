#!/usr/bin/env python3
"""Check security navigation/editing against nullable imported configuration.

Uses an isolated HTTP fixture and mocked writes; never contacts an AC or AP.
Requires the optional Playwright environment used by check_admin_ui.py.
"""
import argparse
import copy
import http.server
import json
import os
from pathlib import Path
import threading
from urllib.parse import urlsplit

from playwright.sync_api import sync_playwright

ROOT = Path(__file__).resolve().parents[1]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--assets', type=Path, default=ROOT/'uacgo/admin/assets')
    parser.add_argument('--chromium', default=os.environ.get('AC100_CHROMIUM_PATH'))
    args = parser.parse_args()
    rule = dict(id='imported-rule', name='Imported rule', aps=['example-ap'],
                groups=None, servers=None, bindings=None, dhcp=True, arp=False,
                filter=False, wired=True, wireless=True)
    protocols = ['ARP', 'ICMPv6 NS', 'ICMPv6 RS', 'DHCP', 'DHCPv6', 'IGMP', 'Broadcast', 'Multicast']
    storm = dict(enabled=False, rate=64, custom=False,
                 protocols=[dict(enabled=False, scope=3, rate=64) for _ in protocols],
                 **{k+'_proxy': dict(enabled=False, scope=3, to_unicast=False)
                    for k in ['arp', 'nd', 'mdns']})
    config = dict(services=[], radios=[], groups=[], templates=[], ap_profiles=[], storm=storm)
    writes = []

    class Handler(http.server.SimpleHTTPRequestHandler):
        def __init__(self, *a, **kw):
            super().__init__(*a, directory=str(args.assets), **kw)

        def log_message(self, *a):
            pass

        def reply(self, value, status=200):
            body = json.dumps(value).encode()
            self.send_response(status)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self):
            path = urlsplit(self.path).path
            if path == '/api/config':
                self.reply(dict(config=config, apply=[], assignments={}, operations={}))
            elif path == '/api/aps':
                self.reply([dict(id='example-ap', name='Example AP', online=True, features={})])
            elif path == '/api/clients':
                self.reply([])
            elif path == '/api/storm/defaults':
                self.reply(dict(defaults=storm, protocols=protocols))
            elif path == '/favicon.ico':
                self.send_response(204)
                self.end_headers()
            else:
                super().do_GET()

        def do_POST(self):
            if self.path != '/api/protection':
                self.reply(dict(error='Unexpected write'), 400)
                return
            value = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
            writes.append(value)
            config['protection'] = value
            self.reply(dict(saved=True), 202)

    server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    try:
        with sync_playwright() as p:
            browser = p.chromium.launch(headless=True, executable_path=args.chromium)
            page = browser.new_page()
            errors = []
            page.on('pageerror', lambda e: errors.append(str(e)))
            cases = [None, {}, dict(servers=None, bindings=None, rules=None),
                     dict(servers=None, bindings=None, rules=[rule]),
                     dict(servers=[], bindings=[], rules=[])]
            for index, protection in enumerate(cases):
                config['protection'] = copy.deepcopy(protection)
                page.goto(f'http://127.0.0.1:{server.server_port}/?case={index}#protection')
                page.wait_for_function("document.querySelector('#connection').textContent === '控制器已连接'", timeout=5000)
                original = page.evaluate('JSON.stringify(data.config.protection)')
                heading = page.locator('[data-nav-group="security"]')
                if heading.get_attribute('aria-expanded') != 'true':
                    heading.click()
                for view in ['storm', 'protection', 'dhcp-servers', 'arp', 'arp-bindings']:
                    if view == 'dhcp-servers':
                        page.locator('#section-navigation [data-view="dhcp-servers"]').click()
                    elif view == 'arp-bindings':
                        page.locator('#section-navigation [data-view="arp-bindings"]').click()
                    else:
                        page.locator(f'#navigation [data-view="{view}"]').click()
                    page.wait_for_function("document.querySelector('#connection').textContent === '控制器已连接'", timeout=5000)
                    assert not page.locator('#toast').inner_text(), page.locator('#toast').inner_text()
                    assert page.locator('#content').inner_text().strip()
                # Exercise the empty-table find/picker paths without saving.
                page.locator('[data-defense-kind="bindings"]').first.click()
                page.locator('#defense-form input[name="ip"]').wait_for(state='visible')
                page.locator('#close-dialog').click()
                assert page.evaluate('JSON.stringify(data.config.protection)') == original, 'Rendering mutated controller state'
                assert not errors, errors
                if index == 3:
                    page.locator('#navigation [data-view="arp"]').click()
                    page.locator('[data-defense-kind="rules"][data-defense-id="imported-rule"]').click()
                    page.locator('#defense-form input[name="name"]').fill('Renamed rule')
                    page.locator('#defense-form button[type="submit"]').click()
                    page.wait_for_function("document.querySelector('#toast').textContent === '防护配置已保存'")
                    saved = writes[-1]
                    assert saved['rules'][0]['name'] == 'Renamed rule'
                    assert saved['rules'][0]['dhcp'] is True, 'ARP editor lost hidden DHCP state'
                    assert saved['rules'][0]['servers'] == [] and saved['rules'][0]['bindings'] == []
                    assert saved['servers'] == [] and saved['bindings'] == []
                    page.evaluate("document.querySelector('#toast').textContent = ''")
            browser.close()
        print('Security UI: 5 nullable configurations, all security pages, empty-table editor, and hidden DHCP preservation passed; no AC/AP contacted.')
    finally:
        server.shutdown()


if __name__ == '__main__':
    main()
