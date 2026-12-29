"""Lifecycle tests for the Harbor adapter. Run from the repository root with
Harbor's Python: python -m unittest benchmarks.terminal_bench.test_incident_agent"""

import asyncio
import http.server
import json
import os
import shutil
import threading
import subprocess
import tempfile
import time
import unittest
from pathlib import Path

from harbor.agents.installed.base import NonZeroAgentExitCodeError

from benchmarks.terminal_bench import incident_agent as agent

REPO = Path(__file__).resolve().parents[2]


def alive(pid: int) -> bool:
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    # A zombie still answers kill(0); it holds no resources.
    state = Path(f"/proc/{pid}/stat").read_text().split()[2] if Path(f"/proc/{pid}/stat").exists() else "Z"
    return state != "Z"


class Lifecycle(unittest.IsolatedAsyncioTestCase):
    async def test_cancel_stops_whole_group(self):
        with tempfile.TemporaryDirectory() as d:
            pids = Path(d) / "pids"
            # The child ignores SIGTERM, so stopping it needs the SIGKILL step.
            script = f"trap '' TERM; sleep 300 & echo $$ $! > {pids}; wait"
            with (Path(d) / "log").open("w") as log:
                task = asyncio.create_task(agent.run_until_done(["sh", "-c", script], Path(d), log))
                while not pids.exists() or not pids.read_text().strip():
                    await asyncio.sleep(0.05)
                agent.STOP_GRACE_SEC = 1
                task.cancel()
                with self.assertRaises(asyncio.CancelledError):
                    await task
            for pid in map(int, pids.read_text().split()):
                deadline = time.time() + 5
                while alive(pid) and time.time() < deadline:
                    await asyncio.sleep(0.05)
                self.assertFalse(alive(pid), f"pid {pid} outlived cancellation")

    async def test_normal_exit_code_returned(self):
        with tempfile.TemporaryDirectory() as d, (Path(d) / "log").open("w") as log:
            self.assertEqual(await agent.run_until_done(["sh", "-c", "exit 3"], Path(d), log), 3)


class Exit(unittest.TestCase):
    def check(self, code, text):
        with tempfile.NamedTemporaryFile("w", suffix=".log") as f:
            f.write(text)
            f.flush()
            agent.check_exit(code, agent.parse_status(text), Path(f.name))

    def test_finished_runs_return(self):
        self.check(0, "run_id=abc\nrun_id=abc status=complete\n")
        self.check(0, "run_id=abc\nrun_id=abc status=incomplete\n")

    def test_failure_before_run_raises(self):
        with self.assertRaisesRegex(NonZeroAgentExitCodeError, "before starting"):
            self.check(1, "incident: environment.container is not running\n")

    def test_failure_during_run_raises(self):
        with self.assertRaisesRegex(NonZeroAgentExitCodeError, "status incomplete"):
            self.check(1, "run_id=abc\nrun_id=abc status=incomplete\nincident: boom\n")

    def test_exit_zero_without_status_raises(self):
        with self.assertRaises(NonZeroAgentExitCodeError):
            self.check(0, "")


class Config(unittest.TestCase):
    def test_generated_config_validates(self):
        binary = REPO / "bin" / "incident"
        if not binary.is_file():
            self.skipTest("build bin/incident first")
        for effort in ("max", None):
            with tempfile.TemporaryDirectory() as d:
                (Path(d) / "incident.md").write_text("instructions")
                text = agent.harness_config("abc123", "deepseek/deepseek-v4.1-flash-1214", effort)
                (Path(d) / "run.yaml").write_text(text)
                self.assertEqual(("reasoning_effort: max" in text), effort == "max")
                r = subprocess.run([str(binary), "validate", "--config", "run.yaml"], cwd=d, capture_output=True, text=True,
                                   env={**os.environ, "OPENROUTER_API_KEY": "x"})
                self.assertEqual(r.returncode, 0, r.stderr)


class FakeModel(http.server.BaseHTTPRequestHandler):
    """Answers the first request with one command and the second with a final message."""

    calls = 0

    def do_POST(self):
        self.rfile.read(int(self.headers["Content-Length"]))
        FakeModel.calls += 1
        if FakeModel.calls == 1:
            message = {"content": None, "tool_calls": [{"id": "c1", "type": "function", "function": {
                "name": "command", "arguments": json.dumps({"command": "echo integration > /tmp/incident-it"})}}]}
            finish = "tool_calls"
        else:
            message, finish = {"content": "done"}, "stop"
        body = json.dumps({"choices": [{"finish_reason": finish, "message": message}],
                           "usage": {"total_tokens": 1, "cost": 0}}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


class Integration(unittest.IsolatedAsyncioTestCase):
    """The real harness binary attaches to a real container Docker started
    outside it, runs the model's command there, and leaves it running.
    Set INCIDENT_TEST_IMAGE to a local image with /bin/bash."""

    async def test_attach_run_and_leave_container(self):
        image = os.environ.get("INCIDENT_TEST_IMAGE")
        binary = REPO / "bin" / "incident"
        if not image or not binary.is_file() or not shutil.which("docker"):
            self.skipTest("needs INCIDENT_TEST_IMAGE, docker, and bin/incident")
        server = http.server.HTTPServer(("127.0.0.1", 0), FakeModel)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.shutdown)
        name = subprocess.run(["docker", "run", "-d", "--network", "none", "--entrypoint", "/bin/sh", image, "-c", "sleep 600"],
                              check=True, capture_output=True, text=True).stdout.strip()
        self.addCleanup(subprocess.run, ["docker", "rm", "-f", name], capture_output=True)
        with tempfile.TemporaryDirectory() as d:
            work = Path(d)
            (work / "incident.md").write_text("Run what is asked.")
            config = agent.harness_config(name, "test-model", None).replace(
                "  instructions: incident.md\n",
                f"  instructions: incident.md\n  endpoint: http://127.0.0.1:{server.server_port}/v1/chat/completions\n  allow_loopback_http: true\n  api_key_env: INCIDENT_TEST_KEY\n")
            (work / "run.yaml").write_text(config)
            os.environ.setdefault("INCIDENT_TEST_KEY", "test")
            with (work / "cli.log").open("w") as log:
                code = await agent.run_until_done([str(binary), "run", "--config", "run.yaml", "--task", "write the file"], work, log)
            text = (work / "cli.log").read_text()
            agent.check_exit(code, agent.parse_status(text), work / "cli.log")
            self.assertEqual(agent.parse_status(text), "complete", text)
        out = subprocess.run(["docker", "exec", name, "cat", "/tmp/incident-it"], capture_output=True, text=True)
        self.assertEqual(out.stdout.strip(), "integration")
        running = subprocess.run(["docker", "inspect", "--format", "{{.State.Running}}", name], capture_output=True, text=True)
        self.assertEqual(running.stdout.strip(), "true")


if __name__ == "__main__":
    unittest.main()
