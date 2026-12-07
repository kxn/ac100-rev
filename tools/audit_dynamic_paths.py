#!/usr/bin/env python3
"""Run the dynamic-path parity regressions against synthetic AP sessions.

Cases live in the normal Go test suite. No original AC or physical AP is
contacted; the tests use ephemeral sockets and synthetic identities.
"""
from pathlib import Path
import subprocess

if __name__ == "__main__":
    root = Path(__file__).resolve().parents[1]
    raise SystemExit(subprocess.run([
        "go", "test", "./admin", "./cweng", "-run",
        "TestReaudit|TestWorkingChannel|TestNotification|TestRadioObservation|TestTimeSync|"
        "TestAPDB|TestMultiLink|TestControllerChecksum|TestMasterClaim|TestFSMGates|"
        "TestAcceptedCommand|TestImageTransferGates|TestOneWayReset|TestMesh|"
        "TestInventory|TestDiscovery|TestUpgradeJoin|TestV4|TestConfigStatusAdds|"
        "TestFSM|TestStandby|TestEncapsulated|TestMaster|TestMulticast|TestWservice|"
        "TestSendTiming|TestCallbackOrder|TestIndirectTimer|TestGoScoped|TestConvergence|TestFourRound|TestReconnect|TestTeardown|TestAdvancedReinit|TestRadioCAPWAPPath|TestBandNavigation|TestPMK|TestStationIdle|TestStationDisable|TestStationMLOMissing|TestAcceptedResponse|TestUnmatchedResponse",
        "-count=1", "-v",
    ], cwd=root / "uacgo").returncode)
