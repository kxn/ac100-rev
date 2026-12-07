#!/usr/bin/env python3
"""Read managed AP status through the existing vendor AC; never start an AC.

Only the fixed GET profiles below can be forwarded. The outer vendor API uses
method=do for its transport, but every embedded AP request is method=get.
Password: AC_VENDOR_PASSWORD or an interactive prompt; never a command argument.
"""
import argparse
from datetime import datetime, timezone
import getpass
from http.cookiejar import CookieJar
import json
import os
from pathlib import Path
import time
from urllib.parse import quote, unquote, urlsplit
from urllib.error import HTTPError, URLError
from urllib.request import HTTPCookieProcessor, ProxyHandler, Request, build_opener


PROFILES = {
    "device": {"device_info": {"name": "info"}},
    "lan-link": {"network": {"name": "lan_status"}},
    "lan-config": {"network": {"name": "lan"}},
    "radios": {"wireless": {"table": "radio_entry"}},
    "clients": {"wireless": {"table": "sta_list"}},
    "hosts": {"hosts_info": {"table": "host_info"}},
}


def map_strings(value, transform):
    if isinstance(value, str):
        return transform(value)
    if isinstance(value, list):
        return [map_strings(v, transform) for v in value]
    if isinstance(value, dict):
        return {k: map_strings(v, transform) for k, v in value.items()}
    return value


def auth_password(password):
    # orgAuthPwd/securityEncode in the vendor login page's su.js.
    key = "RDpbLfCPsJZ7fiv"
    alphabet = (
        "yLwVl0zKqws7LgKPRQ84Mdt708T1qQ3Ha7xv3H7NyU84p21BriUWBU43odz3iP4rBL3cD02KZciXTysVXiV8ngg6vL48rPJyAUw0HurW20xqxv9aYb4M9wK1Ae0wlro510qXeU07kV57fQMc8L6aLgMLwygtc0F10a0Dg70TOoouyFhdysuRMO51yY5ZlOZZLEal1h0t9YQW0Ko7oBwmCAHoic4HYbUyVeU3sfQ1xtXcPcf1aT303wAQhv66qzW"
    )
    # JavaScript charCodeAt uses UTF-16 code units.
    raw = password.encode("utf-16-le")
    units = [int.from_bytes(raw[i:i + 2], "little") for i in range(0, len(raw), 2)]
    return "".join(alphabet[((units[i] if i < len(units) else 187) ^
                             (ord(key[i]) if i < len(key) else 187)) % len(alphabet)]
                   for i in range(max(len(units), len(key))))


class VendorReader:
    def __init__(self, url, timeout=10):
        parts = urlsplit(url)
        if parts.scheme not in {"http", "https"} or not parts.hostname or parts.path not in {"", "/"} or parts.query or parts.fragment or parts.username:
            raise ValueError("--url must be an HTTP(S) origin without credentials")
        self.url = url.rstrip("/")
        self.timeout = timeout
        self.token = None
        self.opener = build_opener(ProxyHandler({}), HTTPCookieProcessor(CookieJar()))

    def _post(self, body, login=False):
        path = "/" if login else "/stok=" + quote(self.token, safe="") + "/ds"
        encoded = map_strings(body, lambda s: quote(s, safe="~()*!.'-"))
        request = Request(self.url + path, data=json.dumps(encoded).encode(),
                          headers={"Content-Type": "application/json; charset=UTF-8"})
        try:
            with self.opener.open(request, timeout=self.timeout) as response:
                data = response.read(4 * 1024 * 1024 + 1)
        except HTTPError as error:
            # HTTPError's default representation includes the session URL.
            raise RuntimeError(f"Vendor HTTP request failed (HTTP {error.code})") from None
        except URLError:
            raise RuntimeError("Vendor HTTP request failed (connection error)") from None
        if len(data) > 4 * 1024 * 1024:
            raise ValueError("vendor response exceeds 4 MiB")
        return map_strings(json.loads(data), unquote)

    def login(self, username, password):
        result = self._post({"method": "do", "login": {
            "username": username, "password": auth_password(password)}}, login=True)
        if result.get("error_code") != 0 or not result.get("stok"):
            raise RuntimeError(f"Login failed (code {result.get('error_code')}); no retry attempted")
        self.token = result["stok"]

    def aps(self):
        rows = []
        start = 0
        while True:
            result = self._post({"method": "get", "apmng_status": {
                "table": "ap_list", "filter": [{"group_id": "0", "ap_status": ["0"]}],
                "para": {"start": start, "end": start + 99}}})
            if result.get("error_code") != 0:
                raise RuntimeError(f"AP inventory failed: {result.get('error_code')}")
            page = result.get("apmng_status", {}).get("ap_list", [])
            for entry in page:
                rows.extend(entry.values())
            if len(page) < 100:
                return rows
            start += 100
            if start >= 10000:
                raise RuntimeError("AP inventory pagination exceeded 10000 rows")

    def query(self, mac, profile):
        # No arbitrary JSON, model actions or configuration setters accepted.
        inner = {"method": "get", **PROFILES[profile]}
        args = {"sub_device_mac": [mac], "is_first": "true", "need_result": "true",
                "request_info": inner}
        deadline = time.monotonic() + 20
        replies = []
        while True:
            result = self._post({"method": "do", "apmng_passthrough": {
                "passthrough_to_subdevice": args}})
            replies.extend(result.get("apmng_passthrough", {}).get("response_info", []))
            if result.get("error_code") not in {0, -40108}:
                return {"error_code": result.get("error_code"), "responses": replies}
            if not result.get("is_continue") or "id" not in result:
                return {"error_code": result.get("error_code"), "responses": replies}
            if time.monotonic() >= deadline:
                return {"error_code": -40108, "responses": replies, "error": "AP query timed out"}
            args = {**args, "is_first": "false", "id": result["id"]}
            time.sleep(0.25)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--url", required=True, help="existing original AC origin")
    parser.add_argument("--username", default="root")
    parser.add_argument("--ap", action="append", default=[], help="entry_id or AP MAC; repeatable")
    parser.add_argument("--profile", action="append", choices=PROFILES, default=[])
    parser.add_argument("--output", required=True, type=Path, help="new private JSON file")
    args = parser.parse_args()
    os.umask(0o077)
    if args.output.exists():
        parser.error("--output already exists; choose a new file")
    reader = VendorReader(args.url)
    reader.login(args.username, os.environ.get("AC_VENDOR_PASSWORD") or getpass.getpass("AC password: "))
    aps = reader.aps()
    result = {"captured_at": datetime.now(timezone.utc).isoformat(), "aps": aps, "queries": []}
    wanted = {s.lower().replace(":", "-") for s in args.ap}
    matched = set()
    for ap in aps:
        keys = {str(ap.get("entry_id", "")), ap.get("mac", "").lower().replace(":", "-")}
        if not wanted.intersection(keys):
            continue
        matched.update(wanted.intersection(keys))
        if ap.get("link_status") != "1":
            result["queries"].append({"entry_id": ap["entry_id"], "error": "AP is offline"})
            continue
        for profile in args.profile or ["device", "lan-link"]:
            result["queries"].append({"entry_id": ap["entry_id"], "profile": profile,
                                      **reader.query(ap["mac"], profile)})
    result["unmatched_aps"] = sorted(wanted - matched)
    with args.output.open("x", encoding="utf-8") as output:
        json.dump(result, output, ensure_ascii=False, indent=2)
        output.write("\n")
    print(f"Saved {len(aps)} AP records and {len(result['queries'])} queries to {args.output}")


if __name__ == "__main__":
    main()
