import importlib.util
from pathlib import Path
import subprocess
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("verify_macos", Path(__file__).with_name("verify-macos-executables.py"))
verify = importlib.util.module_from_spec(spec)
spec.loader.exec_module(verify)


class VerifyMacOSExecutablesTests(unittest.TestCase):
    def run_case(self, archs, build):
        with patch.object(verify.subprocess, "check_output", side_effect=[archs, build]):
            verify.main(["arm64", "/fixture/sirsi"])

    def test_accepts_expected_platform_floor_and_architecture(self):
        self.run_case("arm64\n", " platform MACOS\n minos 13.0\n sdk 27.0\n")

    def test_rejects_wrong_minimum_platform_architecture_or_malformed_output(self):
        for archs, build in (("arm64\n", "platform MACOS\nminos 27.0\n"),
                             ("arm64\n", "platform IOS\nminos 13.0\n"),
                             ("x86_64\n", "platform MACOS\nminos 13.0\n"),
                             ("arm64\n", "minos 13.0\n")):
            with self.subTest(archs=archs, build=build), self.assertRaises(ValueError):
                self.run_case(archs, build)

    def test_inspection_failure_is_not_accepted(self):
        with patch.object(verify.subprocess, "check_output", side_effect=subprocess.CalledProcessError(1, "lipo")):
            with self.assertRaises(subprocess.CalledProcessError):
                verify.main(["arm64", "/fixture/sirsi"])


if __name__ == "__main__":
    unittest.main()
