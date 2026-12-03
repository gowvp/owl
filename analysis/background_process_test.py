"""Test console creation without installing optional AI dependencies."""
import os
import subprocess
import sys
import types
import unittest
from unittest.mock import patch

# Only the subprocess helper is being tested; numpy is not needed here.
with patch.dict(sys.modules, {"numpy": types.ModuleType("numpy")}):
    from frame_capture import _background_process_kwargs


class BackgroundProcessTest(unittest.TestCase):
    def test_background_child(self):
        if os.name == "nt":
            # Spawn an actual Windows console executable through the same
            # keyword arguments used for FFmpeg and FFprobe.
            code = (
                "import ctypes; k = ctypes.windll.kernel32; "
                "print(k.GetConsoleCP(), k.GetConsoleWindow())"
            )
            output = subprocess.check_output(
                [sys.executable, "-c", code],
                timeout=10,
                **_background_process_kwargs(),
            )
            self.assertEqual(output.strip(), b"0 0")
            print("Python background child: console-cp=0 console-window=0")
        else:
            self.assertEqual(_background_process_kwargs(), {})


if __name__ == "__main__":
    unittest.main()
