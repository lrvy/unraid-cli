"""Offline checks for the Mac coordinator. The real guest run supplies acceptance evidence."""
from contextlib import redirect_stdout
import hashlib
import io
import importlib.util
import json
from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import unittest
from unittest.mock import patch
import uuid

spec = importlib.util.spec_from_file_location("system_power", Path(__file__).with_name("system-power.py"))
power = importlib.util.module_from_spec(spec)
spec.loader.exec_module(power)


class PowerDriverTest(unittest.TestCase):
    def setUp(self):
        tmp = TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        self.enterContext(redirect_stdout(io.StringIO()))
        self.driver = power.Driver(SimpleNamespace(lab=root, timeout=5), root)
        self.before, self.after = str(uuid.uuid4()), str(uuid.uuid4())
        self.op = dict(owner=str(uuid.uuid4()), request=str(uuid.uuid4()), input_hash="f" * 64, before_boot=self.before)
        self.driver.state = dict(phase="prepared", initial_boot=self.before, operations={})

    def test_release_binary_checksums(self):
        path = self.driver.dir / "SHA256SUMS"
        agent, cli = "a" * 64, "b" * 64
        manifest = f"{agent}  unraid-agent\n{cli}  unraid-cli\n"
        path.write_text(manifest)
        self.assertEqual(power.package_hashes(path.parent), {"agent": agent, "cli": cli})
        for invalid in (manifest.splitlines()[0], manifest + manifest, manifest.replace(cli, "invalid")):
            path.write_text(invalid)
            with self.assertRaises(RuntimeError):
                power.package_hashes(path.parent)

    def receipt(self, action, status, ref):
        identity = json.dumps([self.op["owner"], self.op["request"]], separators=(",", ":")).encode()
        return dict(id=hashlib.sha256(identity).hexdigest(), request_id=self.op["request"],
                    action="system." + action, owner=self.op["owner"], input_hash=self.op["input_hash"],
                    targets=["host"], status=status, results=[dict(status=status, target="host", evidence=dict(ref=ref))])

    def recover(self, action, before, ref, status):
        self.op["before_boot"] = before
        self.driver.state["operations"][action] = self.op
        self.driver.state["phase"] = "reboot_observed" if action == "reboot" else "shutdown_offline"
        receipt = self.receipt(action, status, ref)
        responses = [power.GuestUnavailable("SSH unavailable"), self.after.encode(), self.after.encode(),
                     json.dumps(receipt).encode(), json.dumps(receipt).encode()]
        with patch.object(self.driver, "guest", side_effect=responses) as guest, patch.object(power, "QMP"), patch.object(power.time, "sleep"):
            self.driver.recover(action)
        self.assertEqual(guest.call_args_list[-2].args, ("lookup", self.op["request"]))
        self.assertEqual(guest.call_args_list[-1].args, ("lookup", receipt["id"]))
        self.assertEqual(self.driver.state["phase"], action + "_verified")
        self.assertEqual(json.loads(self.driver.path.read_text())["operations"][action]["recovered_receipt"], receipt)

    def test_reboot_reconciles_original_identity_across_boots(self):
        self.recover("reboot", self.before, power.boot_ref(self.before) + "->" + power.boot_ref(self.after), "succeeded")

    def test_intent_only_reboot_cannot_pass(self):
        with self.assertRaisesRegex(RuntimeError, "lacks accepted"):
            self.recover("reboot", self.before, "intent:" + power.boot_ref(self.before), "unknown")

    def test_shutdown_requires_external_transition_and_original_unknown(self):
        self.driver.state["phase"] = "shutdown_observed"
        with self.assertRaisesRegex(RuntimeError, "transition"):
            self.driver.recover("shutdown")
        self.recover("shutdown", self.before, power.boot_ref(self.before), "unknown")

    def test_shutdown_cannot_claim_agent_success(self):
        with self.assertRaisesRegex(RuntimeError, "unwitnessed"):
            self.recover("shutdown", self.before, power.boot_ref(self.before), "succeeded")

    def test_poweroff_requires_terminal_observation(self):
        self.driver.state["phase"] = "shutdown_observed"
        self.driver.state["operations"]["shutdown"] = dict(qemu_pid=4321, qmp=dict(event="SHUTDOWN"))
        with patch.object(power.os, "kill", side_effect=ProcessLookupError) as alive:
            self.driver.confirm_poweroff()
        alive.assert_called_once_with(4321, 0)
        self.assertEqual(self.driver.state["phase"], "shutdown_offline")
        self.assertEqual(self.driver.state["operations"]["shutdown"]["terminal_poweroff"], "QEMU process exited")

    def test_unrestored_clock_blocks_power_and_cleanup(self):
        self.driver.state["clock_status"] = "active"
        with self.assertRaisesRegex(RuntimeError, "restoration"):
            self.driver.dispatch("reboot")
        with self.assertRaisesRegex(RuntimeError, "baseline"):
            self.driver.run("cleanup")

    def test_failed_clock_is_recorded_even_when_restored(self):
        report = dict(boot=self.before, verified=False, restored=True)
        replies = (self.before.encode(), json.dumps(report).encode())
        with patch.object(self.driver, "guest", side_effect=replies), patch.object(power, "QMP"):
            with self.assertRaisesRegex(RuntimeError, "did not pass"):
                self.driver.clock("clock")
        state = json.loads(self.driver.path.read_text())
        self.assertEqual(state["clock_status"], "restored")
        self.assertEqual(state["clock"], report)

    def test_does_not_repeat_an_inflight_command(self):
        self.driver.state["phase"] = "reboot_dispatched"
        with patch.object(power.subprocess, "Popen") as cli, self.assertRaisesRegex(RuntimeError, "already dispatched"):
            self.driver.dispatch("reboot")
        cli.assert_not_called()

    def test_rejects_wrong_receipt(self):
        receipt = self.receipt("reboot", "unknown", power.boot_ref(self.before))
        receipt["owner"] = str(uuid.uuid4())
        with self.assertRaisesRegex(RuntimeError, "identity"):
            power.check_receipt(receipt, self.op, "reboot")

    def test_rejects_unrelated_qmp_events(self):
        msg = dict(event="SHUTDOWN", timestamp=dict(seconds=100, microseconds=4),
                   data=dict(guest=True, reason="guest-shutdown"))
        self.assertTrue(power.matching_event("shutdown", msg, 99))
        self.assertFalse(power.matching_event("shutdown", msg, 101))
        self.assertFalse(power.matching_event("reboot", msg, 99))
        msg["data"]["guest"] = False
        self.assertFalse(power.matching_event("shutdown", msg, 99))
        msg.update(event="RESET", data=dict(guest=True, reason="guest-reset"))
        self.assertTrue(power.matching_event("reboot", msg, 99))


if __name__ == "__main__":
    unittest.main()
