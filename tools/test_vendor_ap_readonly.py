import importlib.util
from pathlib import Path
import unittest

spec = importlib.util.spec_from_file_location("vendor_reader", Path(__file__).with_name("vendor_ap_readonly.py"))
reader = importlib.util.module_from_spec(spec)
spec.loader.exec_module(reader)


class VendorReaderTests(unittest.TestCase):
    def test_every_forwarded_profile_is_get_and_targets_one_ap(self):
        client = reader.VendorReader("http://192.0.2.1")
        calls = []
        client._post = lambda request: calls.append(request) or {"error_code": 0}
        for profile in reader.PROFILES:
            client.query("02-00-00-00-00-01", profile)
        for call in calls:
            args = call["apmng_passthrough"]["passthrough_to_subdevice"]
            self.assertEqual(args["request_info"]["method"], "get")
            self.assertEqual(args["sub_device_mac"], ["02-00-00-00-00-01"])
        with self.assertRaises(KeyError):
            client.query("02-00-00-00-00-01", "reboot")
        self.assertEqual(len(calls), len(reader.PROFILES))

    def test_pending_query_polls_same_id_without_resending_first_request(self):
        client = reader.VendorReader("http://192.0.2.1")
        calls = []
        replies = iter([
            {"error_code": -40108, "is_continue": 1, "id": 7},
            {"error_code": 0, "is_continue": 0, "id": 7, "apmng_passthrough": {
                "response_info": [{"report_info": {"network": {
                    "lan_status": {"lan_1": {"phy_status": "1"}}}, "error_code": 0}}]}},
        ])
        def post(request):
            calls.append(request)
            return next(replies)
        client._post = post
        result = client.query("02-00-00-00-00-01", "lan-link")
        first, poll = [call["apmng_passthrough"]["passthrough_to_subdevice"] for call in calls]
        self.assertEqual(first["is_first"], "true")
        self.assertEqual(poll["is_first"], "false")
        self.assertEqual(poll["id"], 7)
        # phy_status is a boolean carrier field, never converted to Mbps.
        status = result["responses"][0]["report_info"]["network"]["lan_status"]["lan_1"]
        self.assertEqual(status, {"phy_status": "1"})


if __name__ == "__main__":
    unittest.main()
