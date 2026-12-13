"""daemon-start.py 的 daemon.log 輪替。"""

import fcntl
import gzip
import importlib.util
import os
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location("daemon_start", os.path.join(HERE, "daemon-start.py"))
daemon_start = importlib.util.module_from_spec(spec)
spec.loader.exec_module(daemon_start)


def gz(path: str) -> bytes:
    with gzip.open(path, "rb") as f:
        return f.read()


class RotateLogTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.dir = self._tmp.name
        self.log = os.path.join(self.dir, "daemon.log")
        open(os.path.join(self.dir, "daemon.lock"), "a").close()

    def tearDown(self):
        self._tmp.cleanup()

    def write(self, path: str, data: bytes):
        with open(path, "wb") as f:
            f.write(data)

    def test_small_log_is_left_alone(self):
        self.write(self.log, b"x" * 10)
        self.assertFalse(daemon_start.rotate_log(self.log, limit=100, keep=3))
        self.assertEqual(open(self.log, "rb").read(), b"x" * 10)
        self.assertFalse(os.path.exists(self.log + ".1.gz"))

    def test_big_log_is_moved_and_compressed_without_losing_bytes(self):
        body = b"line of the daemon\n" * 50
        self.write(self.log, body)
        self.assertTrue(daemon_start.rotate_log(self.log, limit=100, keep=3))
        self.assertFalse(os.path.exists(self.log), "the live name is free for the next daemon to create")
        self.assertEqual(gz(self.log + ".1.gz"), body)
        self.assertEqual(os.listdir(self.dir).count("daemon.log.rotating"), 0)

    def test_only_keep_generations_survive_and_they_shift(self):
        for i, tag in ((1, b"gen1"), (2, b"gen2"), (3, b"gen3")):
            with gzip.open(f"{self.log}.{i}.gz", "wb") as f:
                f.write(tag)
        self.write(self.log, b"x" * 500)
        self.assertTrue(daemon_start.rotate_log(self.log, limit=100, keep=3))
        self.assertEqual(gz(self.log + ".1.gz"), b"x" * 500)
        self.assertEqual(gz(self.log + ".2.gz"), b"gen1")
        self.assertEqual(gz(self.log + ".3.gz"), b"gen2")
        self.assertFalse(os.path.exists(self.log + ".4.gz"))

    def test_a_live_daemon_holding_the_lock_blocks_rotation(self):
        self.write(self.log, b"x" * 500)
        with open(os.path.join(self.dir, "daemon.lock"), "a") as holder:
            fcntl.flock(holder.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
            self.assertFalse(daemon_start.rotate_log(self.log, limit=100, keep=3))
        self.assertEqual(open(self.log, "rb").read(), b"x" * 500, "the live log is untouched")

    def test_a_rotation_interrupted_midway_is_finished_next_time(self):
        self.write(self.log + ".rotating", b"half done\n")
        self.assertTrue(daemon_start.rotate_log(self.log, limit=100, keep=3))
        self.assertEqual(gz(self.log + ".1.gz"), b"half done\n")
        self.assertFalse(os.path.exists(self.log + ".rotating"))


class EngineSelectorTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.dir = self._tmp.name
        self.log = os.path.join(self.dir, "daemon.log")
        self.orig_env = {k: os.environ.get(k) for k in ("AM_DAEMON_ENGINE", "AM_DATA_DIR", "AM_RUST_BIN", "AM_GO_BIN", "AM_GO_LIVE_ARGS")}
        for k in self.orig_env:
            os.environ.pop(k, None)

    def tearDown(self):
        for k, v in self.orig_env.items():
            if v is None:
                os.environ.pop(k, None)
            else:
                os.environ[k] = v
        self._tmp.cleanup()

    def test_defaults_to_go_live_when_selector_absent(self):
        engine = daemon_start.resolve_engine(None, self.dir, self.log)
        self.assertEqual(engine, "go")
        exe, argv = daemon_start.build_exec_spec(engine)
        self.assertEqual(exe, "./target/release/agents-managerd-go")
        self.assertEqual(argv, ["./target/release/agents-managerd-go", "--live"])

    def test_legacy_rust_selector_is_read_as_go(self):
        with open(os.path.join(self.dir, "daemon.engine"), "w", encoding="utf-8") as f:
            f.write("rust\n")
        self.assertEqual(daemon_start.resolve_engine(None, self.dir, self.log), "go")

    def test_reads_go_selector_and_uses_live_flag(self):
        with open(os.path.join(self.dir, "daemon.engine"), "w", encoding="utf-8") as f:
            f.write("go\n")
        engine = daemon_start.resolve_engine(None, self.dir, self.log)
        self.assertEqual(engine, "go")
        exe, argv = daemon_start.build_exec_spec(engine)
        self.assertEqual(exe, "./target/release/agents-managerd-go")
        self.assertEqual(argv, ["./target/release/agents-managerd-go", "--live"])

    def test_cli_flag_beats_env_and_file_and_supports_custom_live_args(self):
        with open(os.path.join(self.dir, "daemon.engine"), "w", encoding="utf-8") as f:
            f.write("go\n")
        os.environ["AM_DAEMON_ENGINE"] = "go"
        self.assertEqual(daemon_start.resolve_engine("rust", self.dir, self.log), "go")
        os.environ["AM_GO_LIVE_ARGS"] = "--live --port 7799"
        exe, argv = daemon_start.build_exec_spec("go")
        self.assertEqual(exe, "./target/release/agents-managerd-go")
        self.assertEqual(argv, ["./target/release/agents-managerd-go", "--live", "--port", "7799"])

    def test_invalid_selector_or_symlink_fails_closed(self):
        selector = os.path.join(self.dir, "daemon.engine")
        with open(selector, "w", encoding="utf-8") as f:
            f.write("bogus\n")
        with self.assertRaises(ValueError):
            daemon_start.resolve_engine(None, self.dir, self.log)
        os.remove(selector)
        target = os.path.join(self.dir, "real")
        with open(target, "w", encoding="utf-8") as f:
            f.write("go\n")
        os.symlink(target, selector)
        with self.assertRaises(ValueError):
            daemon_start.resolve_engine(None, self.dir, self.log)


if __name__ == "__main__":
    unittest.main()
